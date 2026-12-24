package gitstore

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordedBatchCall struct {
	branch  string
	files   []BatchFile
	message string
	author  CommitAuthor
}

type mockRemoteProvider struct {
	inner *MemoryProvider

	mu              sync.Mutex
	batchCalls      []recordedBatchCall
	saveCalls       int
	compareCalls    int
	prCalls         int
	historyCalls    []string
	failNextBatches int
	failErr         error
	batchHook       func(ctx context.Context, branch string, files []BatchFile, message string) error
	useBlobSHA      bool
}

func newMockRemoteProvider(t *testing.T) *mockRemoteProvider {
	t.Helper()
	mem, err := NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	return &mockRemoteProvider{inner: mem}
}

func (m *mockRemoteProvider) GetFile(ctx context.Context, branch, p string) (*FileContent, error) {
	fc, err := m.inner.GetFile(ctx, branch, p)
	if err != nil || !m.useBlobSHA {
		return fc, err
	}
	// Simulate a 40-char Git blob SHA-1 that differs from ContentSHA (SHA-256).
	cp := *fc
	cp.SHA = "blob1-" + ContentSHA(fc.Content)[:34]
	return &cp, nil
}

func (m *mockRemoteProvider) ListFiles(ctx context.Context, branch, dir string) ([]string, error) {
	files, err := m.inner.ListFiles(ctx, branch, dir)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, ErrNotFound
	}
	return files, nil
}

func (m *mockRemoteProvider) SaveFile(ctx context.Context, branch, p string, content []byte, message string) error {
	m.mu.Lock()
	m.saveCalls++
	m.mu.Unlock()
	return m.inner.SaveFile(ctx, branch, p, content, message)
}

func (m *mockRemoteProvider) CommitBatch(ctx context.Context, branch string, files []BatchFile, message string) error {
	m.mu.Lock()
	hook := m.batchHook
	failLeft := m.failNextBatches
	failErr := m.failErr
	if failLeft > 0 {
		m.failNextBatches--
	}
	m.mu.Unlock()

	if hook != nil {
		if err := hook(ctx, branch, files, message); err != nil {
			return err
		}
	}
	if failLeft > 0 {
		if failErr == nil {
			failErr = errors.New("simulated remote error")
		}
		return failErr
	}

	copied := make([]BatchFile, len(files))
	for i, f := range files {
		copied[i] = BatchFile{
			Path:    f.Path,
			Content: append([]byte(nil), f.Content...),
			Delete:  f.Delete,
		}
	}
	m.mu.Lock()
	m.batchCalls = append(m.batchCalls, recordedBatchCall{
		branch:  branch,
		files:   copied,
		message: message,
		author:  AuthorFromContext(ctx, "", ""),
	})
	m.mu.Unlock()
	return m.inner.CommitBatch(ctx, branch, files, message)
}

func (m *mockRemoteProvider) CompareBranches(ctx context.Context, base, head string) (*BranchDiff, error) {
	m.mu.Lock()
	m.compareCalls++
	m.mu.Unlock()
	return m.inner.CompareBranches(ctx, base, head)
}

func (m *mockRemoteProvider) CreateAndMergePR(ctx context.Context, sourceBranch, targetBranch, title, body string) (*PullRequest, error) {
	m.mu.Lock()
	m.prCalls++
	m.mu.Unlock()
	return m.inner.CreateAndMergePR(ctx, sourceBranch, targetBranch, title, body)
}

func (m *mockRemoteProvider) ListFileHistory(ctx context.Context, branch, p string, limit int) ([]FileCommit, error) {
	m.mu.Lock()
	m.historyCalls = append(m.historyCalls, p)
	m.mu.Unlock()
	return m.inner.ListFileHistory(ctx, branch, p, limit)
}

func (m *mockRemoteProvider) GetFileAtRef(ctx context.Context, ref, p string) (*FileContent, error) {
	return m.inner.GetFileAtRef(ctx, ref, p)
}

func (m *mockRemoteProvider) getBatchCalls() []recordedBatchCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedBatchCall, len(m.batchCalls))
	copy(out, m.batchCalls)
	return out
}

func TestBatchingProviderCoalescesMultipleEditsAndReadYourOwnWrites(t *testing.T) {
	ctx := context.Background()
	remote := newMockRemoteProvider(t)
	_ = remote.inner.SaveFile(ctx, "draft", "content/keep.md", []byte("keep"), "seed")
	_ = remote.inner.SaveFile(ctx, "draft", "content/old.md", []byte("old"), "seed")

	bp := NewBatchingProvider(remote, BatchConfig{
		Window:   120 * time.Millisecond,
		MaxDelay: 500 * time.Millisecond,
	})
	defer bp.Close(ctx)

	// Multiple edits across files + repeated edit to same file + delete
	if err := bp.SaveFile(ctx, "draft", "content/a.md", []byte("a1"), "edit a1"); err != nil {
		t.Fatal(err)
	}
	if err := bp.SaveFile(ctx, "draft", "content/a.md", []byte("a2"), "edit a2"); err != nil {
		t.Fatal(err)
	}
	if err := bp.SaveFile(ctx, "draft", "content/b.md", []byte("b1"), "edit b1"); err != nil {
		t.Fatal(err)
	}
	if err := bp.SaveFile(ctx, "draft", "brandnew/x.md", []byte("new"), "add brandnew"); err != nil {
		t.Fatal(err)
	}
	if err := bp.CommitBatch(ctx, "draft", []BatchFile{{Path: "content/old.md", Delete: true}}, "delete old"); err != nil {
		t.Fatal(err)
	}

	// Read-your-own-writes before flush
	fcA, err := bp.GetFile(ctx, "draft", "content/a.md")
	if err != nil || string(fcA.Content) != "a2" {
		t.Fatalf("expected buffered content a2, got %+v err=%v", fcA, err)
	}
	if _, err := bp.GetFile(ctx, "draft", "content/old.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for buffered delete, got %v", err)
	}
	listContent, err := bp.ListFiles(ctx, "draft", "content")
	if err != nil {
		t.Fatalf("ListFiles content: %v", err)
	}
	wantContent := []string{"content/a.md", "content/b.md", "content/keep.md"}
	if !reflect.DeepEqual(listContent, wantContent) {
		t.Fatalf("expected %v, got %v", wantContent, listContent)
	}
	listNewDir, err := bp.ListFiles(ctx, "draft", "brandnew")
	if err != nil {
		t.Fatalf("ListFiles brandnew: %v", err)
	}
	if !reflect.DeepEqual(listNewDir, []string{"brandnew/x.md"}) {
		t.Fatalf("expected [brandnew/x.md], got %v", listNewDir)
	}
	if len(remote.getBatchCalls()) != 0 {
		t.Fatalf("expected 0 remote CommitBatch calls before window elapses, got %d", len(remote.getBatchCalls()))
	}

	if err := bp.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	calls := remote.getBatchCalls()
	if len(calls) != 1 {
		t.Fatalf("expected exactly 1 coalesced CommitBatch call, got %d", len(calls))
	}
	if len(calls[0].files) != 4 {
		t.Fatalf("expected 4 files in coalesced batch, got %d: %+v", len(calls[0].files), calls[0].files)
	}
	st := bp.Status()
	if st.FlushedCommits != 1 || st.FlushedFiles != 4 || st.CoalescedWrites != 1 || st.PendingFiles != 0 {
		t.Fatalf("unexpected BatchStatus: %+v", st)
	}
}

func TestBatchingProviderOptimisticConcurrencyAndPostFlushSHA(t *testing.T) {
	ctx := context.Background()
	remote := newMockRemoteProvider(t)
	remote.useBlobSHA = true

	bp := NewBatchingProvider(remote, BatchConfig{
		Window: 1 * time.Second,
	})
	defer bp.Close(ctx)

	// Create-only write succeeds, duplicate fails with ErrConflict
	if err := bp.SaveFile(WithCreateOnly(ctx), "draft", "content/cas.md", []byte("v1"), "create"); err != nil {
		t.Fatalf("create-only failed: %v", err)
	}
	if err := bp.SaveFile(WithCreateOnly(ctx), "draft", "content/cas.md", []byte("dup"), "dup"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on buffered create-only, got %v", err)
	}

	fc1, err := bp.GetFile(ctx, "draft", "content/cas.md")
	if err != nil {
		t.Fatal(err)
	}
	// Matching SHA succeeds on buffered file; stale SHA fails
	if err := bp.SaveFile(WithExpectedSHA(ctx, fc1.SHA), "draft", "content/cas.md", []byte("v2"), "update v2"); err != nil {
		t.Fatalf("matching expected_sha on buffered file failed: %v", err)
	}
	if err := bp.SaveFile(WithExpectedSHA(ctx, fc1.SHA), "draft", "content/cas.md", []byte("stale"), "stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on stale buffered SHA, got %v", err)
	}

	// Capture ContentSHA returned while buffered, flush to remote (which returns blob1-... SHA),
	// then update using that buffered ContentSHA!
	fc2, _ := bp.GetFile(ctx, "draft", "content/cas.md")
	if err := bp.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if err := bp.SaveFile(WithExpectedSHA(ctx, fc2.SHA), "draft", "content/cas.md", []byte("v3"), "update v3 post-flush"); err != nil {
		t.Fatalf("expected post-flush CAS with ContentSHA to match remote file, got: %v", err)
	}
	if err := bp.Flush(ctx); err != nil {
		t.Fatalf("Flush v3: %v", err)
	}

	// Create-only against existing remote file must fail with ErrConflict
	if err := bp.SaveFile(WithCreateOnly(ctx), "draft", "content/cas.md", []byte("dup-remote"), "dup"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on create-only for existing remote file, got %v", err)
	}

	// Concurrent race with same expected_sha: exactly 1 winner and 1 ErrConflict
	remoteFC, err := bp.GetFile(ctx, "draft", "content/cas.md")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var wins, conflicts atomic.Int32
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			err := bp.SaveFile(WithExpectedSHA(ctx, remoteFC.SHA), "draft", "content/cas.md", []byte(fmt.Sprintf("race-%d", idx)), "race")
			if err == nil {
				wins.Add(1)
			} else if errors.Is(err, ErrConflict) {
				conflicts.Add(1)
			} else {
				t.Errorf("unexpected race error: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if wins.Load() != 1 || conflicts.Load() != 1 {
		t.Fatalf("expected 1 win and 1 conflict, got wins=%d conflicts=%d", wins.Load(), conflicts.Load())
	}
}

func TestBatchingProviderCreateThenDeleteCollapsesToNoOp(t *testing.T) {
	ctx := context.Background()
	remote := newMockRemoteProvider(t)

	bp := NewBatchingProvider(remote, BatchConfig{
		Window: 1 * time.Second,
	})
	defer bp.Close(ctx)

	if err := bp.SaveFile(WithCreateOnly(ctx), "draft", "content/temp.md", []byte("tmp"), "create temp"); err != nil {
		t.Fatal(err)
	}
	if err := bp.CommitBatch(ctx, "draft", []BatchFile{{Path: "content/temp.md", Delete: true}}, "delete temp"); err != nil {
		t.Fatal(err)
	}
	if err := bp.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if calls := remote.getBatchCalls(); len(calls) != 0 {
		t.Fatalf("expected create-then-delete to collapse to 0 remote commits, got %d", len(calls))
	}

	// Also verify non-createOnly create-then-delete (checked against remote before dropping)
	if err := bp.SaveFile(ctx, "draft", "content/temp2.md", []byte("tmp2"), "create temp2"); err != nil {
		t.Fatal(err)
	}
	if err := bp.CommitBatch(ctx, "draft", []BatchFile{{Path: "content/temp2.md", Delete: true}}, "delete temp2"); err != nil {
		t.Fatal(err)
	}
	if err := bp.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if calls := remote.getBatchCalls(); len(calls) != 0 {
		t.Fatalf("expected remote-absent create-then-delete to collapse to 0 remote commits, got %d", len(calls))
	}
}

func TestBatchingProviderMaxFilesMaxBytesAndMaxDelay(t *testing.T) {
	ctx := context.Background()

	// 1. MaxFiles triggers immediate flush
	remote1 := newMockRemoteProvider(t)
	bp1 := NewBatchingProvider(remote1, BatchConfig{
		Window:   10 * time.Second,
		MaxFiles: 3,
	})
	defer bp1.Close(ctx)

	for i := 0; i < 3; i++ {
		if err := bp1.SaveFile(ctx, "draft", fmt.Sprintf("content/f%d.md", i), []byte("x"), "save"); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, time.Second, func() bool { return len(remote1.getBatchCalls()) == 1 })

	// 2. MaxBytes triggers immediate flush
	remote2 := newMockRemoteProvider(t)
	bp2 := NewBatchingProvider(remote2, BatchConfig{
		Window:   10 * time.Second,
		MaxFiles: 100,
		MaxBytes: 10,
	})
	defer bp2.Close(ctx)

	if err := bp2.SaveFile(ctx, "draft", "content/big.md", []byte("0123456789abcdef"), "big"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return len(remote2.getBatchCalls()) == 1 })

	// 3. MaxDelay prevents starvation under continuous writes
	remote3 := newMockRemoteProvider(t)
	bp3 := NewBatchingProvider(remote3, BatchConfig{
		Window:   80 * time.Millisecond,
		MaxDelay: 160 * time.Millisecond,
	})
	defer bp3.Close(ctx)

	deadline := time.Now().Add(260 * time.Millisecond)
	idx := 0
	for time.Now().Before(deadline) {
		_ = bp3.SaveFile(ctx, "draft", fmt.Sprintf("content/s%d.md", idx), []byte("v"), "stream")
		idx++
		time.Sleep(25 * time.Millisecond)
	}
	if len(remote3.getBatchCalls()) == 0 {
		t.Fatalf("expected MaxDelay to flush despite continuous writes")
	}
}

func TestBatchingProviderAutoFlushBarriersAndPassiveHistory(t *testing.T) {
	ctx := context.Background()
	remote := newMockRemoteProvider(t)
	bp := NewBatchingProvider(remote, BatchConfig{
		Window: 10 * time.Second,
	})
	defer bp.Close(ctx)

	if err := bp.SaveFile(ctx, "draft", "content/p1.md", []byte("v1"), "p1"); err != nil {
		t.Fatal(err)
	}

	// Passive HEAD SHA poll (empty path) must NOT flush
	if _, err := bp.ListFileHistory(ctx, "draft", "", 1); err != nil {
		t.Fatal(err)
	}
	if len(remote.getBatchCalls()) != 0 {
		t.Fatalf("expected empty-path ListFileHistory not to flush pending batch")
	}

	// Querying history for a different path must NOT flush
	if _, err := bp.ListFileHistory(ctx, "draft", "content/other.md", 1); err != nil {
		t.Fatal(err)
	}
	if len(remote.getBatchCalls()) != 0 {
		t.Fatalf("expected unrelated-path ListFileHistory not to flush pending batch")
	}

	// Querying history for the pending path MUST flush
	if _, err := bp.ListFileHistory(ctx, "draft", "content/p1.md", 1); err != nil {
		t.Fatal(err)
	}
	if len(remote.getBatchCalls()) != 1 {
		t.Fatalf("expected pending-path ListFileHistory to flush, got %d commits", len(remote.getBatchCalls()))
	}

	// CompareBranches flushes before comparing
	if err := bp.SaveFile(ctx, "draft", "content/p2.md", []byte("v2"), "p2"); err != nil {
		t.Fatal(err)
	}
	diff, err := bp.CompareBranches(ctx, "live", "draft")
	if err != nil {
		t.Fatal(err)
	}
	if len(remote.getBatchCalls()) != 2 || len(diff.Files) != 2 {
		t.Fatalf("expected CompareBranches to flush p2 (calls=%d, diffFiles=%d)", len(remote.getBatchCalls()), len(diff.Files))
	}

	// CreateAndMergePR flushes before merging
	if err := bp.SaveFile(ctx, "draft", "content/p3.md", []byte("v3"), "p3"); err != nil {
		t.Fatal(err)
	}
	if _, err := bp.CreateAndMergePR(ctx, "draft", "live", "Publish", "Body"); err != nil {
		t.Fatal(err)
	}
	if len(remote.getBatchCalls()) != 3 {
		t.Fatalf("expected CreateAndMergePR to flush p3, got %d calls", len(remote.getBatchCalls()))
	}
	liveFC, err := remote.inner.GetFile(ctx, "live", "content/p3.md")
	if err != nil || string(liveFC.Content) != "v3" {
		t.Fatalf("expected p3 merged into live, got %+v err=%v", liveFC, err)
	}
}

func TestBatchingProviderMultiAuthorAttribution(t *testing.T) {
	ctx := context.Background()
	remote := newMockRemoteProvider(t)
	bp := NewBatchingProvider(remote, BatchConfig{
		Window: 10 * time.Second,
	})
	defer bp.Close(ctx)

	aliceCtx := WithAuthor(ctx, CommitAuthor{Name: "Alice", Email: "alice@example.com"})
	bobCtx := WithAuthor(ctx, CommitAuthor{Name: "Bob", Email: "bob@example.com"})

	_ = bp.SaveFile(aliceCtx, "draft", "content/a.md", []byte("a"), "edit a")
	_ = bp.SaveFile(bobCtx, "draft", "content/b.md", []byte("b"), "edit b")
	if err := bp.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	calls := remote.getBatchCalls()
	if len(calls) != 1 {
		t.Fatalf("expected 1 batch commit, got %d", len(calls))
	}
	if calls[0].author.Email != "bob@example.com" {
		t.Fatalf("expected primary author bob@example.com, got %+v", calls[0].author)
	}
	if !strings.Contains(calls[0].message, "Co-authored-by: Alice <alice@example.com>") {
		t.Fatalf("expected Co-authored-by trailer for Alice, got:\n%s", calls[0].message)
	}

	// Single author should not include Co-authored-by trailer
	_ = bp.SaveFile(aliceCtx, "draft", "content/c.md", []byte("c"), "edit c")
	if err := bp.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	calls = remote.getBatchCalls()
	if strings.Contains(calls[1].message, "Co-authored-by:") {
		t.Fatalf("did not expect Co-authored-by for single author, got:\n%s", calls[1].message)
	}
}

func TestBatchingProviderRetryPreservesNewerWrites(t *testing.T) {
	ctx := context.Background()
	remote := newMockRemoteProvider(t)
	bp := NewBatchingProvider(remote, BatchConfig{
		Window:    20 * time.Millisecond,
		RetryBase: 25 * time.Millisecond,
	})
	defer bp.Close(ctx)

	entered := make(chan struct{})
	release := make(chan struct{})
	var firstAttempt atomic.Bool
	firstAttempt.Store(true)
	remote.batchHook = func(_ context.Context, _ string, _ []BatchFile, _ string) error {
		if firstAttempt.CompareAndSwap(true, false) {
			close(entered)
			<-release
			return errors.New("transient 502")
		}
		return nil
	}

	_ = bp.SaveFile(ctx, "draft", "content/a.md", []byte("a-v1"), "a1")
	_ = bp.SaveFile(ctx, "draft", "content/b.md", []byte("b-v1"), "b1")

	<-entered
	// While flush #1 is in flight, overwrite a.md with a newer version.
	_ = bp.SaveFile(ctx, "draft", "content/a.md", []byte("a-v2"), "a2")
	close(release)

	// Retry should succeed and commit a-v2 (NOT clobber with a-v1) AND re-queued b-v1.
	waitFor(t, 2*time.Second, func() bool { return len(remote.getBatchCalls()) == 1 })

	fcA, err := remote.inner.GetFile(ctx, "draft", "content/a.md")
	if err != nil || string(fcA.Content) != "a-v2" {
		t.Fatalf("expected newer a-v2 preserved after retry, got %+v err=%v", fcA, err)
	}
	fcB, err := remote.inner.GetFile(ctx, "draft", "content/b.md")
	if err != nil || string(fcB.Content) != "b-v1" {
		t.Fatalf("expected failed b-v1 re-queued and committed on retry, got %+v err=%v", fcB, err)
	}
}

func TestBatchingProviderCloseAndPassthrough(t *testing.T) {
	ctx := context.Background()

	// Close flushes pending writes before returning
	remote := newMockRemoteProvider(t)
	bp := NewBatchingProvider(remote, BatchConfig{
		Window: 10 * time.Second,
	})
	_ = bp.SaveFile(ctx, "draft", "content/final.md", []byte("bye"), "final")
	if err := bp.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if len(remote.getBatchCalls()) != 1 {
		t.Fatalf("expected Close to flush pending commit, got %d", len(remote.getBatchCalls()))
	}

	// Window <= 0 runs in passthrough mode (calls inner.SaveFile directly)
	remotePT := newMockRemoteProvider(t)
	pt := NewBatchingProvider(remotePT, BatchConfig{Window: 0})
	if err := pt.SaveFile(ctx, "draft", "content/direct.md", []byte("dir"), "direct"); err != nil {
		t.Fatal(err)
	}
	if pt.Status().Enabled {
		t.Fatalf("expected Enabled=false when Window=0")
	}
	remotePT.mu.Lock()
	saves := remotePT.saveCalls
	remotePT.mu.Unlock()
	if saves != 1 || len(remotePT.getBatchCalls()) != 0 {
		t.Fatalf("expected passthrough SaveFile=1 and CommitBatch=0, got saves=%d batches=%d", saves, len(remotePT.getBatchCalls()))
	}

	// FindBatchingProvider traverses SitePrefixProvider wrapper
	wrapped := NewSitePrefixProvider(bp, "")
	if got := FindBatchingProvider(wrapped); got != bp {
		t.Fatalf("expected FindBatchingProvider to locate BatchingProvider through SitePrefixProvider")
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for condition after %s", timeout)
}

func TestFormatBatchCommitMessageDeterministic(t *testing.T) {
	files := []BatchFile{{Path: "a.md"}, {Path: "b.md"}}
	msgs := []string{"edit a", "edit a", "edit b"}
	authors := []CommitAuthor{
		{Name: "Alice", Email: "alice@example.com"},
		{Name: "Bob", Email: "bob@example.com"},
		{Name: "Alice", Email: "ALICE@example.com"},
	}
	msg, primary := formatBatchCommitMessage(files, msgs, authors)
	if primary.Email != "ALICE@example.com" {
		t.Fatalf("unexpected primary author: %+v", primary)
	}
	if !strings.HasPrefix(msg, "cms: batch 2 file(s) (3 edits)") {
		t.Fatalf("unexpected subject: %q", msg)
	}
	if strings.Count(msg, "Co-authored-by:") != 1 || !strings.Contains(msg, "Bob <bob@example.com>") {
		t.Fatalf("unexpected trailers: %q", msg)
	}

	// Ensure deterministic path sorting works in batch flush
	remote := newMockRemoteProvider(&testing.T{})
	bp := NewBatchingProvider(remote, BatchConfig{Window: time.Second})
	_ = bp.SaveFile(context.Background(), "draft", "z.md", []byte("z"), "z")
	_ = bp.SaveFile(context.Background(), "draft", "a.md", []byte("a"), "a")
	_ = bp.Flush(context.Background())
	got := remote.getBatchCalls()[0].files
	paths := []string{got[0].Path, got[1].Path}
	if !sort.StringsAreSorted(paths) {
		t.Fatalf("expected sorted flush paths, got %v", paths)
	}
}
