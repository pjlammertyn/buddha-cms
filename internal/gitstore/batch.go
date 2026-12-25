package gitstore

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultBatchMaxDelayFactor = 6
	defaultBatchMaxFiles       = 25
	defaultBatchMaxBytes       = 4 << 20 // 4 MiB
	defaultBatchFlushTimeout   = 30 * time.Second
	maxBatchRetryBackoff       = 60 * time.Second
	maxBatchMessageLines       = 50
)

// BatchConfig configures write coalescing for BatchingProvider.
type BatchConfig struct {
	// Window is the debounce delay after a write before flushing pending edits.
	// A value <= 0 disables batching (passthrough mode).
	Window time.Duration
	// MaxDelay is the maximum time from the earliest unflushed write before forcing a flush.
	// Defaults to 6 * Window (clamped >= Window).
	MaxDelay time.Duration
	// MaxFiles triggers an immediate background flush once this many distinct files are pending.
	// Defaults to 25.
	MaxFiles int
	// MaxBytes triggers an immediate background flush once pending payload bytes reach this limit.
	// Defaults to 4 MiB.
	MaxBytes int
	// FlushTimeout bounds background timer/threshold flushes. Defaults to 30s.
	FlushTimeout time.Duration
	// RetryBase is the base exponential backoff delay after a failed background flush.
	// Defaults to min(Window, 5s).
	RetryBase time.Duration
	// OnFlush is invoked outside the mutex after each flush attempt.
	OnFlush func(FlushEvent)
}

// FlushEvent describes the outcome of a single batched commit flush.
type FlushEvent struct {
	Branch   string
	Files    int
	Writes   int
	Bytes    int
	Duration time.Duration
	Err      error
}

// BatchStatus exposes live queue and throughput metrics for BatchingProvider.
type BatchStatus struct {
	Enabled         bool     `json:"enabled"`
	WindowMS        int64    `json:"window_ms"`
	MaxDelayMS      int64    `json:"max_delay_ms"`
	MaxFiles        int      `json:"max_files"`
	MaxBytes        int      `json:"max_bytes"`
	PendingFiles    int      `json:"pending_files"`
	PendingBytes    int      `json:"pending_bytes"`
	PendingPaths    []string `json:"pending_paths"`
	Flushing        bool     `json:"flushing"`
	FlushedCommits  int64    `json:"flushed_commits"`
	FlushedFiles    int64    `json:"flushed_files"`
	CoalescedWrites int64    `json:"coalesced_writes"`
	LastFlushAt     string   `json:"last_flush_at,omitempty"`
	LastError       string   `json:"last_error,omitempty"`
}

type pendingFile struct {
	Path             string
	Content          []byte
	Delete           bool
	SHA              string
	KnownNewOnRemote bool
}

type branchQueue struct {
	pending       map[string]*pendingFile
	inflight      map[string]*pendingFile
	messages      []string
	authors       []CommitAuthor
	firstQueuedAt time.Time
	totalBytes    int
	timer         *time.Timer
	flushing      bool
	flushDone     chan struct{}
	retryCount    int
	lastFlushErr  error
	lastFlushAt   time.Time
	pathGen       map[string]uint64
}

type flushSnapshot struct {
	branch        string
	filesMap      map[string]*pendingFile
	files         []BatchFile
	messages      []string
	authors       []CommitAuthor
	firstQueuedAt time.Time
	bytes         int
	writes        int
}

// BatchingProvider wraps a remote Provider and coalesces rapid SaveFile / CommitBatch
// writes into single atomic multi-file commits while preserving read-your-own-writes
// consistency and optimistic concurrency checks (expected_sha / create_only).
type BatchingProvider struct {
	inner Provider
	cfg   BatchConfig

	mu              sync.Mutex
	branches        map[string]*branchQueue
	closed          bool
	flushedCommits  int64
	flushedFiles    int64
	coalescedWrites int64
	lastFlushAt     time.Time
	lastError       string

	wg sync.WaitGroup
}

// NewBatchingProvider constructs a BatchingProvider wrapping inner with normalized defaults.
func NewBatchingProvider(inner Provider, cfg BatchConfig) *BatchingProvider {
	if cfg.Window > 0 {
		if cfg.MaxDelay <= 0 {
			cfg.MaxDelay = cfg.Window * defaultBatchMaxDelayFactor
		}
		if cfg.MaxDelay < cfg.Window {
			cfg.MaxDelay = cfg.Window
		}
		if cfg.RetryBase <= 0 {
			cfg.RetryBase = cfg.Window
			if cfg.RetryBase > 5*time.Second {
				cfg.RetryBase = 5 * time.Second
			}
		}
	}
	if cfg.MaxFiles <= 0 {
		cfg.MaxFiles = defaultBatchMaxFiles
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = defaultBatchMaxBytes
	}
	if cfg.FlushTimeout <= 0 {
		cfg.FlushTimeout = defaultBatchFlushTimeout
	}
	return &BatchingProvider{
		inner:    inner,
		cfg:      cfg,
		branches: make(map[string]*branchQueue),
	}
}

// Unwrap returns the underlying Provider.
func (b *BatchingProvider) Unwrap() Provider {
	if b == nil {
		return nil
	}
	return b.inner
}

// FindBatchingProvider walks any Unwrap() chain on p and returns the first *BatchingProvider, or nil.
func FindBatchingProvider(p Provider) *BatchingProvider {
	for p != nil {
		if bp, ok := p.(*BatchingProvider); ok {
			return bp
		}
		if unwrapper, ok := p.(interface{ Unwrap() Provider }); ok {
			p = unwrapper.Unwrap()
			continue
		}
		break
	}
	return nil
}

func cleanBatchPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(trimmed, "\\", "/")), "/")
	if clean == "." {
		return ""
	}
	return clean
}

func matchesExpectedSHA(expected, curSHA string, curContent []byte) bool {
	if expected == "" {
		return true
	}
	return curSHA == expected || ContentSHA(curContent) == expected
}

func (b *BatchingProvider) isPassthroughLocked() bool {
	return b.cfg.Window <= 0 || b.closed
}

func (b *BatchingProvider) ensureBranchLocked(branch string) *branchQueue {
	br := b.branches[branch]
	if br == nil {
		br = &branchQueue{
			pending: make(map[string]*pendingFile),
			pathGen: make(map[string]uint64),
		}
		b.branches[branch] = br
	}
	return br
}

func (b *BatchingProvider) recomputeBytesLocked(br *branchQueue) {
	total := 0
	for _, pf := range br.pending {
		if !pf.Delete {
			total += len(pf.Content)
		}
	}
	br.totalBytes = total
}

func (b *BatchingProvider) stopTimerLocked(br *branchQueue) {
	if br.timer != nil {
		br.timer.Stop()
		br.timer = nil
	}
}

func (b *BatchingProvider) armTimerLocked(branch string, br *branchQueue) {
	b.stopTimerLocked(br)
	if b.closed || b.cfg.Window <= 0 || len(br.pending) == 0 {
		return
	}
	delay := b.cfg.Window
	if !br.firstQueuedAt.IsZero() && b.cfg.MaxDelay > 0 {
		remaining := b.cfg.MaxDelay - time.Since(br.firstQueuedAt)
		if remaining < 0 {
			remaining = 0
		}
		if remaining < delay {
			delay = remaining
		}
	}
	br.timer = time.AfterFunc(delay, func() {
		b.flushBranchAsync(branch)
	})
}

func (b *BatchingProvider) armRetryTimerLocked(branch string, br *branchQueue) {
	b.stopTimerLocked(br)
	if b.closed || len(br.pending) == 0 {
		return
	}
	shift := br.retryCount - 1
	if shift < 0 {
		shift = 0
	}
	if shift > 5 {
		shift = 5
	}
	base := b.cfg.RetryBase
	if base <= 0 {
		base = time.Second
	}
	delay := base << shift
	if delay > maxBatchRetryBackoff || delay <= 0 {
		delay = maxBatchRetryBackoff
	}
	br.timer = time.AfterFunc(delay, func() {
		b.flushBranchAsync(branch)
	})
}

func (b *BatchingProvider) takeFlushSnapshotLocked(branch string, br *branchQueue) *flushSnapshot {
	b.stopTimerLocked(br)

	paths := make([]string, 0, len(br.pending))
	for p := range br.pending {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	filesMap := make(map[string]*pendingFile, len(br.pending))
	files := make([]BatchFile, 0, len(paths))
	totalBytes := 0
	for _, p := range paths {
		pf := br.pending[p]
		filesMap[p] = pf
		bf := BatchFile{Path: pf.Path, Delete: pf.Delete}
		if !pf.Delete {
			bf.Content = append([]byte(nil), pf.Content...)
			totalBytes += len(pf.Content)
		}
		files = append(files, bf)
	}

	snap := &flushSnapshot{
		branch:        branch,
		filesMap:      filesMap,
		files:         files,
		messages:      br.messages,
		authors:       br.authors,
		firstQueuedAt: br.firstQueuedAt,
		bytes:         totalBytes,
		writes:        len(br.messages),
	}
	if snap.writes == 0 {
		snap.writes = len(files)
	}

	br.inflight = filesMap
	br.pending = make(map[string]*pendingFile)
	br.messages = nil
	br.authors = nil
	br.totalBytes = 0
	br.firstQueuedAt = time.Time{}
	br.flushing = true
	br.flushDone = make(chan struct{})
	return snap
}

func (b *BatchingProvider) flushBranchAsync(branch string) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	br := b.branches[branch]
	if br == nil || br.flushing || len(br.pending) == 0 {
		b.mu.Unlock()
		return
	}
	snap := b.takeFlushSnapshotLocked(branch, br)
	b.wg.Add(1)
	b.mu.Unlock()

	defer b.wg.Done()
	ctx, cancel := context.WithTimeout(context.Background(), b.cfg.FlushTimeout)
	defer cancel()
	_ = b.executeFlush(ctx, snap)
}

func (b *BatchingProvider) executeFlush(ctx context.Context, snap *flushSnapshot) error {
	start := time.Now()
	commitMsg, primaryAuthor := formatBatchCommitMessage(snap.files, snap.messages, snap.authors)

	commitCtx := ctx
	if strings.TrimSpace(primaryAuthor.Email) != "" {
		commitCtx = WithAuthor(commitCtx, primaryAuthor)
	}

	err := b.inner.CommitBatch(commitCtx, snap.branch, snap.files, commitMsg)
	dur := time.Since(start)
	now := time.Now().UTC()

	b.mu.Lock()
	br := b.ensureBranchLocked(snap.branch)
	if err != nil {
		// Re-queue any entries not superseded by newer pending edits that arrived during flush.
		for p, oldPF := range snap.filesMap {
			if _, exists := br.pending[p]; !exists {
				br.pending[p] = oldPF
			}
		}
		if len(snap.messages) > 0 {
			mergedMsgs := make([]string, 0, len(snap.messages)+len(br.messages))
			mergedMsgs = append(mergedMsgs, snap.messages...)
			mergedMsgs = append(mergedMsgs, br.messages...)
			br.messages = mergedMsgs
		}
		if len(snap.authors) > 0 {
			mergedAuthors := make([]CommitAuthor, 0, len(snap.authors)+len(br.authors))
			mergedAuthors = append(mergedAuthors, snap.authors...)
			mergedAuthors = append(mergedAuthors, br.authors...)
			br.authors = mergedAuthors
		}
		if br.firstQueuedAt.IsZero() || (!snap.firstQueuedAt.IsZero() && snap.firstQueuedAt.Before(br.firstQueuedAt)) {
			br.firstQueuedAt = snap.firstQueuedAt
		}
		b.recomputeBytesLocked(br)
		br.retryCount++
		br.lastFlushErr = err
		br.lastFlushAt = now
		b.lastFlushAt = now
		b.lastError = err.Error()
		br.inflight = nil
		br.flushing = false
		done := br.flushDone
		br.flushDone = nil
		if !b.closed && len(br.pending) > 0 {
			b.armRetryTimerLocked(snap.branch, br)
		}
		if done != nil {
			close(done)
		}
		b.mu.Unlock()
	} else {
		br.retryCount = 0
		br.lastFlushErr = nil
		br.lastFlushAt = now
		b.lastFlushAt = now
		b.lastError = ""
		b.flushedCommits++
		b.flushedFiles += int64(len(snap.files))
		br.inflight = nil
		br.flushing = false
		done := br.flushDone
		br.flushDone = nil
		if !b.closed && len(br.pending) > 0 {
			b.armTimerLocked(snap.branch, br)
		}
		if done != nil {
			close(done)
		}
		b.mu.Unlock()
	}

	if b.cfg.OnFlush != nil {
		b.cfg.OnFlush(FlushEvent{
			Branch:   snap.branch,
			Files:    len(snap.files),
			Writes:   snap.writes,
			Bytes:    snap.bytes,
			Duration: dur,
			Err:      err,
		})
	}
	return err
}

func formatBatchCommitMessage(files []BatchFile, messages []string, authors []CommitAuthor) (string, CommitAuthor) {
	var primary CommitAuthor
	for i := len(authors) - 1; i >= 0; i-- {
		if strings.TrimSpace(authors[i].Email) != "" {
			primary = authors[i]
			break
		}
	}
	primaryEmailLow := strings.ToLower(strings.TrimSpace(primary.Email))

	var coAuthors []CommitAuthor
	seenEmails := make(map[string]bool)
	if primaryEmailLow != "" {
		seenEmails[primaryEmailLow] = true
	}
	for _, a := range authors {
		email := strings.TrimSpace(a.Email)
		if email == "" {
			continue
		}
		low := strings.ToLower(email)
		if seenEmails[low] {
			continue
		}
		seenEmails[low] = true
		name := strings.TrimSpace(a.Name)
		if name == "" {
			name = email
		}
		coAuthors = append(coAuthors, CommitAuthor{Name: name, Email: email})
	}

	var dedupMsgs []string
	seenMsgs := make(map[string]bool)
	for _, m := range messages {
		trimmed := strings.TrimSpace(m)
		if trimmed == "" || seenMsgs[trimmed] {
			continue
		}
		seenMsgs[trimmed] = true
		dedupMsgs = append(dedupMsgs, trimmed)
	}

	var sb strings.Builder
	switch {
	case len(dedupMsgs) == 0:
		fmt.Fprintf(&sb, "cms: batch %d file(s)", len(files))
	case len(dedupMsgs) == 1:
		sb.WriteString(dedupMsgs[0])
	case len(files) == 1:
		sb.WriteString(dedupMsgs[len(dedupMsgs)-1])
		prior := dedupMsgs[:len(dedupMsgs)-1]
		sb.WriteString("\n")
		writeMessageBulletList(&sb, prior)
	default:
		fmt.Fprintf(&sb, "cms: batch %d file(s) (%d edits)\n", len(files), len(messages))
		writeMessageBulletList(&sb, dedupMsgs)
	}

	if len(coAuthors) > 0 {
		sb.WriteString("\n")
		for _, ca := range coAuthors {
			fmt.Fprintf(&sb, "\nCo-authored-by: %s <%s>", ca.Name, ca.Email)
		}
	}
	return sb.String(), primary
}

func writeMessageBulletList(sb *strings.Builder, msgs []string) {
	limit := len(msgs)
	if limit > maxBatchMessageLines {
		limit = maxBatchMessageLines
	}
	for i := 0; i < limit; i++ {
		fmt.Fprintf(sb, "\n- %s", msgs[i])
	}
	if len(msgs) > limit {
		fmt.Fprintf(sb, "\n- ... and %d more", len(msgs)-limit)
	}
}

func (b *BatchingProvider) afterEnqueueLocked(ctx context.Context, branch string, br *branchQueue) {
	overThreshold := len(br.pending) >= b.cfg.MaxFiles || br.totalBytes >= b.cfg.MaxBytes
	if overThreshold {
		if !br.flushing && !b.closed {
			snap := b.takeFlushSnapshotLocked(branch, br)
			b.wg.Add(1)
			b.mu.Unlock()
			// #nosec G118 -- intentionally detached background flush with explicit timeout
			go func() {
				defer b.wg.Done()
				flushCtx, cancel := context.WithTimeout(context.Background(), b.cfg.FlushTimeout)
				defer cancel()
				_ = b.executeFlush(flushCtx, snap)
			}()
			return
		}
		if br.flushing && (len(br.pending) >= 2*b.cfg.MaxFiles || br.totalBytes >= 2*b.cfg.MaxBytes) {
			b.mu.Unlock()
			_ = b.FlushBranch(ctx, branch)
			return
		}
	}
	b.armTimerLocked(branch, br)
	b.mu.Unlock()
}

func (b *BatchingProvider) recordMessageAndAuthorLocked(ctx context.Context, br *branchQueue, message string) {
	if br.firstQueuedAt.IsZero() {
		br.firstQueuedAt = time.Now()
	}
	trimmed := strings.TrimSpace(message)
	if trimmed != "" {
		br.messages = append(br.messages, trimmed)
	}
	author := AuthorFromContext(ctx, "", "")
	if strings.TrimSpace(author.Email) != "" {
		br.authors = append(br.authors, author)
	}
}

func (b *BatchingProvider) lookupBufferedLocked(branch, clean string) (*pendingFile, bool) {
	br := b.branches[branch]
	if br == nil {
		return nil, false
	}
	if pf, ok := br.pending[clean]; ok {
		return pf, true
	}
	if pf, ok := br.inflight[clean]; ok {
		return pf, true
	}
	return nil, false
}

func (b *BatchingProvider) hasPendingBranch(branch string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	br := b.branches[branch]
	return br != nil && (br.flushing || len(br.pending) > 0)
}

func (b *BatchingProvider) hasPendingPath(branch, cleanPath string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	br := b.branches[branch]
	if br == nil {
		return false
	}
	if _, ok := br.pending[cleanPath]; ok {
		return true
	}
	if _, ok := br.inflight[cleanPath]; ok {
		return true
	}
	return false
}

// GetFile checks pending and in-flight buffers before falling back to inner.GetFile.
func (b *BatchingProvider) GetFile(ctx context.Context, branch, filePath string) (*FileContent, error) {
	clean := cleanBatchPath(filePath)
	b.mu.Lock()
	pf, ok := b.lookupBufferedLocked(branch, clean)
	if ok {
		if pf.Delete {
			b.mu.Unlock()
			return nil, ErrNotFound
		}
		cp := append([]byte(nil), pf.Content...)
		sha := pf.SHA
		p := pf.Path
		b.mu.Unlock()
		return &FileContent{
			Path:    p,
			Content: cp,
			SHA:     sha,
		}, nil
	}
	b.mu.Unlock()
	return b.inner.GetFile(ctx, branch, filePath)
}

// ListFiles merges pending and in-flight additions/deletions on top of inner.ListFiles.
func (b *BatchingProvider) ListFiles(ctx context.Context, branch, dir string) ([]string, error) {
	files, err := b.inner.ListFiles(ctx, branch, dir)
	innerNotFound := errors.Is(err, ErrNotFound)
	if err != nil && !innerNotFound {
		return nil, err
	}

	cleanDir := strings.Trim(cleanBatchPath(dir), "/")
	prefix := ""
	if cleanDir != "" {
		prefix = cleanDir + "/"
	}

	set := make(map[string]struct{}, len(files))
	for _, f := range files {
		set[f] = struct{}{}
	}

	b.mu.Lock()
	if br := b.branches[branch]; br != nil {
		applyOverlay := func(m map[string]*pendingFile) {
			for p, pf := range m {
				if prefix != "" && !strings.HasPrefix(p, prefix) {
					continue
				}
				if pf.Delete {
					delete(set, p)
				} else {
					set[p] = struct{}{}
				}
			}
		}
		applyOverlay(br.inflight)
		applyOverlay(br.pending)
	}
	b.mu.Unlock()

	if innerNotFound && len(set) == 0 {
		return nil, ErrNotFound
	}
	out := make([]string, 0, len(set))
	for f := range set {
		out = append(out, f)
	}
	sort.Strings(out)
	return out, nil
}

// SaveFile buffers the write (enforcing expected_sha / create_only CAS) and schedules a batched commit.
func (b *BatchingProvider) SaveFile(ctx context.Context, branch, filePath string, content []byte, message string) error {
	clean := cleanBatchPath(filePath)
	expected, hasExpected := ExpectedSHAFromContext(ctx)
	createOnly := !hasExpected && CreateOnlyFromContext(ctx)
	dataCopy := append([]byte(nil), content...)
	newSHA := ContentSHA(dataCopy)

	b.mu.Lock()
	if b.isPassthroughLocked() {
		b.mu.Unlock()
		return b.inner.SaveFile(ctx, branch, filePath, content, message)
	}

	br := b.ensureBranchLocked(branch)
	if pf, found := b.lookupBufferedLocked(branch, clean); found {
		if pf.Delete {
			if hasExpected {
				b.mu.Unlock()
				return ErrConflict
			}
			// Re-creating a pending-deleted path is allowed for createOnly.
		} else {
			if createOnly {
				b.mu.Unlock()
				return ErrConflict
			}
			if hasExpected && !matchesExpectedSHA(expected, pf.SHA, pf.Content) {
				b.mu.Unlock()
				return ErrConflict
			}
		}
		knownNew := (createOnly && pf.Delete) || (!pf.Delete && pf.KnownNewOnRemote)
		if _, hadPending := br.pending[clean]; hadPending {
			b.coalescedWrites++
		}
		br.pending[clean] = &pendingFile{
			Path:             clean,
			Content:          dataCopy,
			SHA:              newSHA,
			KnownNewOnRemote: knownNew,
		}
		br.pathGen[clean]++
		b.recomputeBytesLocked(br)
		b.recordMessageAndAuthorLocked(ctx, br, message)
		b.afterEnqueueLocked(ctx, branch, br)
		return nil
	}

	if !hasExpected && !createOnly {
		br.pending[clean] = &pendingFile{
			Path:    clean,
			Content: dataCopy,
			SHA:     newSHA,
		}
		br.pathGen[clean]++
		b.recomputeBytesLocked(br)
		b.recordMessageAndAuthorLocked(ctx, br, message)
		b.afterEnqueueLocked(ctx, branch, br)
		return nil
	}

	// Path is not buffered locally and CAS was requested: validate against remote without holding b.mu.
	gen := br.pathGen[clean]
	b.mu.Unlock()

	fc, err := b.inner.GetFile(ctx, branch, clean)
	if hasExpected {
		if errors.Is(err, ErrNotFound) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if !matchesExpectedSHA(expected, fc.SHA, fc.Content) {
			return ErrConflict
		}
	} else if createOnly {
		if err == nil {
			return ErrConflict
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
	}

	b.mu.Lock()
	if b.isPassthroughLocked() {
		b.mu.Unlock()
		return b.inner.SaveFile(ctx, branch, filePath, content, message)
	}
	br = b.ensureBranchLocked(branch)
	knownNew := createOnly
	if br.pathGen[clean] != gen {
		// Another write touched this path while we checked remote.
		if pf, found := b.lookupBufferedLocked(branch, clean); found {
			if pf.Delete {
				if hasExpected {
					b.mu.Unlock()
					return ErrConflict
				}
				knownNew = false
			} else {
				if createOnly || (hasExpected && !matchesExpectedSHA(expected, pf.SHA, pf.Content)) {
					b.mu.Unlock()
					return ErrConflict
				}
				knownNew = pf.KnownNewOnRemote
			}
		} else {
			// Concurrent edit already flushed to remote.
			b.mu.Unlock()
			return ErrConflict
		}
	}
	if _, hadPending := br.pending[clean]; hadPending {
		b.coalescedWrites++
	}
	br.pending[clean] = &pendingFile{
		Path:             clean,
		Content:          dataCopy,
		SHA:              newSHA,
		KnownNewOnRemote: knownNew,
	}
	br.pathGen[clean]++
	b.recomputeBytesLocked(br)
	b.recordMessageAndAuthorLocked(ctx, br, message)
	b.afterEnqueueLocked(ctx, branch, br)
	return nil
}

// CommitBatch buffers multiple file mutations atomically into the branch queue.
func (b *BatchingProvider) CommitBatch(ctx context.Context, branch string, files []BatchFile, message string) error {
	if len(files) == 0 {
		return nil
	}

	b.mu.Lock()
	if b.isPassthroughLocked() {
		b.mu.Unlock()
		return b.inner.CommitBatch(ctx, branch, files, message)
	}

	// Identify create-then-delete candidates that aren't known to be new yet so we can check remote outside b.mu.
	br := b.ensureBranchLocked(branch)
	var checkRemote []string
	seenCheck := make(map[string]bool)
	for _, f := range files {
		if !f.Delete {
			continue
		}
		clean := cleanBatchPath(f.Path)
		if seenCheck[clean] {
			continue
		}
		if br.inflight != nil {
			if _, inFlight := br.inflight[clean]; inFlight {
				continue
			}
		}
		if pf, ok := br.pending[clean]; ok && !pf.Delete && !pf.KnownNewOnRemote {
			seenCheck[clean] = true
			checkRemote = append(checkRemote, clean)
		}
	}
	b.mu.Unlock()

	absentOnRemote := make(map[string]bool, len(checkRemote))
	for _, clean := range checkRemote {
		_, err := b.inner.GetFile(ctx, branch, clean)
		if errors.Is(err, ErrNotFound) {
			absentOnRemote[clean] = true
		} else if err != nil {
			return err
		}
	}

	b.mu.Lock()
	if b.isPassthroughLocked() {
		b.mu.Unlock()
		return b.inner.CommitBatch(ctx, branch, files, message)
	}
	br = b.ensureBranchLocked(branch)
	for _, f := range files {
		clean := cleanBatchPath(f.Path)
		inFlight := false
		if br.inflight != nil {
			_, inFlight = br.inflight[clean]
		}
		existing, hadPending := br.pending[clean]

		if f.Delete {
			if hadPending && !existing.Delete && !inFlight && (existing.KnownNewOnRemote || absentOnRemote[clean]) {
				delete(br.pending, clean)
				b.coalescedWrites++
			} else {
				if hadPending {
					b.coalescedWrites++
				}
				br.pending[clean] = &pendingFile{
					Path:   clean,
					Delete: true,
				}
			}
			br.pathGen[clean]++
			continue
		}

		dataCopy := append([]byte(nil), f.Content...)
		knownNew := false
		if hadPending && !existing.Delete && existing.KnownNewOnRemote {
			knownNew = true
		}
		if hadPending {
			b.coalescedWrites++
		}
		br.pending[clean] = &pendingFile{
			Path:             clean,
			Content:          dataCopy,
			SHA:              ContentSHA(dataCopy),
			KnownNewOnRemote: knownNew,
		}
		br.pathGen[clean]++
	}
	b.recomputeBytesLocked(br)
	if len(br.pending) > 0 {
		b.recordMessageAndAuthorLocked(ctx, br, message)
		b.afterEnqueueLocked(ctx, branch, br)
	} else {
		br.messages = nil
		br.authors = nil
		br.firstQueuedAt = time.Time{}
		b.stopTimerLocked(br)
		b.mu.Unlock()
	}
	return nil
}

// CompareBranches flushes base and head before comparing them on the remote provider.
func (b *BatchingProvider) CompareBranches(ctx context.Context, base, head string) (*BranchDiff, error) {
	if err := b.FlushBranch(ctx, base); err != nil {
		return nil, err
	}
	if head != base {
		if err := b.FlushBranch(ctx, head); err != nil {
			return nil, err
		}
	}
	return b.inner.CompareBranches(ctx, base, head)
}

// CreateAndMergePR flushes sourceBranch and targetBranch before opening and merging the PR/MR.
func (b *BatchingProvider) CreateAndMergePR(ctx context.Context, sourceBranch, targetBranch, title, body string) (*PullRequest, error) {
	if err := b.FlushBranch(ctx, sourceBranch); err != nil {
		return nil, err
	}
	if targetBranch != sourceBranch {
		if err := b.FlushBranch(ctx, targetBranch); err != nil {
			return nil, err
		}
	}
	return b.inner.CreateAndMergePR(ctx, sourceBranch, targetBranch, title, body)
}

// ListFileHistory flushes branch only when querying history for a specific path with pending/in-flight edits,
// so lightweight HEAD SHA polling (path == "") never prematurely breaks open a batch window.
func (b *BatchingProvider) ListFileHistory(ctx context.Context, branch, filePath string, limit int) ([]FileCommit, error) {
	clean := cleanBatchPath(filePath)
	if clean != "" && b.hasPendingPath(branch, clean) {
		if err := b.FlushBranch(ctx, branch); err != nil {
			return nil, err
		}
	}
	return b.inner.ListFileHistory(ctx, branch, filePath, limit)
}

// GetFileAtRef flushes ref if it matches a branch name with pending/in-flight edits.
func (b *BatchingProvider) GetFileAtRef(ctx context.Context, ref, filePath string) (*FileContent, error) {
	if b.hasPendingBranch(ref) {
		if err := b.FlushBranch(ctx, ref); err != nil {
			return nil, err
		}
	}
	return b.inner.GetFileAtRef(ctx, ref, filePath)
}

// FlushBranch waits for any in-flight flush and commits all pending writes for branch.
func (b *BatchingProvider) FlushBranch(ctx context.Context, branch string) error {
	for {
		b.mu.Lock()
		br := b.branches[branch]
		if br == nil || (!br.flushing && len(br.pending) == 0) {
			b.mu.Unlock()
			return nil
		}
		if br.flushing {
			done := br.flushDone
			b.mu.Unlock()
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
			b.mu.Lock()
			err := br.lastFlushErr
			b.mu.Unlock()
			if err != nil {
				return err
			}
			continue
		}
		snap := b.takeFlushSnapshotLocked(branch, br)
		b.mu.Unlock()

		if err := b.executeFlush(ctx, snap); err != nil {
			return err
		}
	}
}

// Flush commits all pending edits across every branch.
func (b *BatchingProvider) Flush(ctx context.Context) error {
	b.mu.Lock()
	var branches []string
	for name, br := range b.branches {
		if br != nil && (br.flushing || len(br.pending) > 0) {
			branches = append(branches, name)
		}
	}
	b.mu.Unlock()
	sort.Strings(branches)

	var errs []error
	for _, branch := range branches {
		if err := b.FlushBranch(ctx, branch); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Close stops batch timers, waits for active background flushes, and flushes any remaining edits.
func (b *BatchingProvider) Close(ctx context.Context) error {
	b.mu.Lock()
	b.closed = true
	for _, br := range b.branches {
		b.stopTimerLocked(br)
	}
	b.mu.Unlock()

	wgDone := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(wgDone)
	}()
	select {
	case <-wgDone:
	case <-ctx.Done():
		return ctx.Err()
	}
	return b.Flush(ctx)
}

// Status returns a snapshot of current queue depth, config, and batching metrics.
func (b *BatchingProvider) Status() BatchStatus {
	b.mu.Lock()
	defer b.mu.Unlock()

	st := BatchStatus{
		Enabled:         b.cfg.Window > 0,
		WindowMS:        b.cfg.Window.Milliseconds(),
		MaxDelayMS:      b.cfg.MaxDelay.Milliseconds(),
		MaxFiles:        b.cfg.MaxFiles,
		MaxBytes:        b.cfg.MaxBytes,
		PendingPaths:    []string{},
		FlushedCommits:  b.flushedCommits,
		FlushedFiles:    b.flushedFiles,
		CoalescedWrites: b.coalescedWrites,
		LastError:       b.lastError,
	}
	if !b.lastFlushAt.IsZero() {
		st.LastFlushAt = b.lastFlushAt.Format(time.RFC3339)
	}

	seenPaths := make(map[string]bool)
	for _, br := range b.branches {
		if br == nil {
			continue
		}
		if br.flushing {
			st.Flushing = true
		}
		for p, pf := range br.pending {
			if !seenPaths[p] {
				seenPaths[p] = true
				st.PendingPaths = append(st.PendingPaths, p)
			}
			st.PendingFiles++
			if !pf.Delete {
				st.PendingBytes += len(pf.Content)
			}
		}
	}
	sort.Strings(st.PendingPaths)
	return st
}
