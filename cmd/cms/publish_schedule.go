package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"buddha-cms/internal/gitstore"
)

const (
	publishSchedulePrimaryPath         = "site/content/publish-schedule.yaml"
	publishScheduleLegacyPath          = "content/publish-schedule.yaml"
	defaultPublishSchedulePollInterval = 15 * time.Second
	remoteScheduleRefreshInterval      = 60 * time.Second
)

// PublishSchedule represents a scheduled Draft -> Live release stored in Git on the Draft branch.
type PublishSchedule struct {
	Active        bool   `yaml:"active" json:"active"`
	Status        string `yaml:"status,omitempty" json:"status,omitempty"` // "", "scheduled", "failed"
	PublishAt     string `yaml:"publish_at,omitempty" json:"publish_at,omitempty"`
	Title         string `yaml:"title,omitempty" json:"title,omitempty"`
	Body          string `yaml:"body,omitempty" json:"body,omitempty"`
	ScheduledBy   string `yaml:"scheduled_by,omitempty" json:"scheduled_by,omitempty"`
	ScheduledName string `yaml:"scheduled_name,omitempty" json:"scheduled_name,omitempty"`
	ScheduledAt   string `yaml:"scheduled_at,omitempty" json:"scheduled_at,omitempty"`
	LastAttemptAt string `yaml:"last_attempt_at,omitempty" json:"last_attempt_at,omitempty"`
	LastError     string `yaml:"last_error,omitempty" json:"last_error,omitempty"`
}

func isPublishScheduleFile(cleanPath string) bool {
	low := strings.ToLower(strings.TrimSpace(cleanPath))
	switch low {
	case "site/content/publish-schedule.yaml", "content/publish-schedule.yaml",
		"site/content/publish-schedule.yml", "content/publish-schedule.yml":
		return true
	default:
		return false
	}
}

func (s *cmsServer) nowUTC() time.Time {
	if s.clockNow != nil {
		return s.clockNow().UTC()
	}
	return time.Now().UTC()
}

func (s *cmsServer) currentUserIdentity(r *http.Request) (name, email string) {
	if s.auth == nil || !s.auth.Enabled() {
		return "", ""
	}
	sess, ok := s.auth.CurrentSession(r)
	if !ok || sess == nil {
		return "", ""
	}
	return strings.TrimSpace(sess.Name), strings.TrimSpace(sess.Email)
}

func clonePublishSchedule(src *PublishSchedule) *PublishSchedule {
	if src == nil {
		return &PublishSchedule{Active: false}
	}
	cp := *src
	return &cp
}

func (s *cmsServer) setCachedPublishSchedule(sched *PublishSchedule, loadedAt time.Time) {
	cp := clonePublishSchedule(sched)
	s.scheduleCacheMu.Lock()
	s.scheduleCache = cp
	s.scheduleCacheLoaded = true
	s.scheduleCacheLoadedAt = loadedAt
	s.scheduleCacheMu.Unlock()
}

func (s *cmsServer) invalidatePublishScheduleCache() {
	s.scheduleCacheMu.Lock()
	s.scheduleCacheLoaded = false
	s.scheduleCacheMu.Unlock()
}

func (s *cmsServer) getCachedPublishSchedule() (*PublishSchedule, time.Time, bool) {
	s.scheduleCacheMu.RLock()
	defer s.scheduleCacheMu.RUnlock()
	if !s.scheduleCacheLoaded {
		return nil, time.Time{}, false
	}
	return clonePublishSchedule(s.scheduleCache), s.scheduleCacheLoadedAt, true
}

func (s *cmsServer) ensureScheduleWakeCh() chan struct{} {
	s.scheduleCacheMu.Lock()
	defer s.scheduleCacheMu.Unlock()
	if s.scheduleWakeCh == nil {
		s.scheduleWakeCh = make(chan struct{}, 1)
	}
	return s.scheduleWakeCh
}

func (s *cmsServer) notifyPublishScheduler() {
	s.scheduleCacheMu.RLock()
	ch := s.scheduleWakeCh
	s.scheduleCacheMu.RUnlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *cmsServer) loadPublishSchedule(ctx context.Context) (*PublishSchedule, string, []byte, error) {
	foundPath := publishSchedulePrimaryPath
	fc, err := s.store.GetFile(ctx, s.draftBranch, publishSchedulePrimaryPath)
	if err != nil && errors.Is(err, gitstore.ErrNotFound) {
		foundPath = publishScheduleLegacyPath
		fc, err = s.store.GetFile(ctx, s.draftBranch, publishScheduleLegacyPath)
	}
	if err != nil {
		if errors.Is(err, gitstore.ErrNotFound) {
			inactive := &PublishSchedule{Active: false}
			s.setCachedPublishSchedule(inactive, s.nowUTC())
			return inactive, "", nil, nil
		}
		return nil, "", nil, err
	}

	var sched PublishSchedule
	if err := yaml.Unmarshal(fc.Content, &sched); err != nil {
		return nil, "", nil, fmt.Errorf("parse %s: %w", foundPath, err)
	}
	if sched.Active && strings.TrimSpace(sched.Status) == "" {
		sched.Status = "scheduled"
	}
	s.setCachedPublishSchedule(&sched, s.nowUTC())
	return clonePublishSchedule(&sched), foundPath, append([]byte(nil), fc.Content...), nil
}

func (s *cmsServer) deletePublishScheduleFile(ctx context.Context, existingPath, message string) error {
	if existingPath == "" {
		s.setCachedPublishSchedule(&PublishSchedule{Active: false}, s.nowUTC())
		return nil
	}
	if err := s.store.CommitBatch(ctx, s.draftBranch, []gitstore.BatchFile{
		{Path: existingPath, Delete: true},
	}, message); err != nil {
		return err
	}
	s.setCachedPublishSchedule(&PublishSchedule{Active: false}, s.nowUTC())
	return nil
}

func (s *cmsServer) filteredCMSDiffFiles(ctx context.Context) (*gitstore.BranchDiff, error) {
	diff, err := s.store.CompareBranches(ctx, s.liveBranch, s.draftBranch)
	if err != nil {
		return nil, err
	}
	filtered := *diff
	filtered.Files = make([]gitstore.DiffFile, 0, len(diff.Files))
	for _, f := range diff.Files {
		if isCMSManagedPath(f.Path) && !isPublishScheduleFile(f.Path) {
			filtered.Files = append(filtered.Files, f)
		}
	}
	if len(filtered.Files) == 0 {
		filtered.AheadBy = 0
	}
	return &filtered, nil
}

func (s *cmsServer) handleGetReviewSchedule(w http.ResponseWriter, r *http.Request) {
	sched, _, _, err := s.loadPublishSchedule(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, sched)
}

func (s *cmsServer) handleSaveReviewSchedule(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	defer r.Body.Close()

	var req struct {
		PublishAt string `json:"publish_at"`
		Title     string `json:"title"`
		Body      string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}

	rawAt := strings.TrimSpace(req.PublishAt)
	if rawAt == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "publish_at is required"})
		return
	}
	parsedAt, err := time.Parse(time.RFC3339Nano, rawAt)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "publish_at must be a valid RFC3339 timestamp"})
		return
	}
	now := s.nowUTC()
	if !parsedAt.After(now) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "publish_at must be in the future"})
		return
	}

	title := strings.TrimSpace(req.Title)
	body := strings.TrimSpace(req.Body)
	if len(title) > 200 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "title must be at most 200 characters"})
		return
	}
	if len(body) > 4000 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body must be at most 4000 characters"})
		return
	}
	if title == "" {
		title = fmt.Sprintf("CMS Publish: %s -> %s", s.draftBranch, s.liveBranch)
	}

	s.publishMu.Lock()
	defer s.publishMu.Unlock()

	diff, err := s.filteredCMSDiffFiles(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if len(diff.Files) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no pending changes to schedule"})
		return
	}

	_, existingPath, _, err := s.loadPublishSchedule(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	targetPath := existingPath
	if targetPath == "" {
		targetPath = publishSchedulePrimaryPath
	}

	name, email := s.currentUserIdentity(r)
	sched := &PublishSchedule{
		Active:        true,
		Status:        "scheduled",
		PublishAt:     parsedAt.UTC().Format(time.RFC3339),
		Title:         title,
		Body:          body,
		ScheduledName: name,
		ScheduledBy:   email,
		ScheduledAt:   now.Format(time.RFC3339),
	}

	raw, err := yaml.Marshal(sched)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	commitMsg := fmt.Sprintf("cms: schedule publish for %s", sched.PublishAt)
	if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, targetPath, raw, commitMsg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.setCachedPublishSchedule(sched, s.nowUTC())
	s.notifyPublishScheduler()
	writeJSON(w, http.StatusOK, sched)
}

func (s *cmsServer) handleCancelReviewSchedule(w http.ResponseWriter, r *http.Request) {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()

	_, existingPath, _, err := s.loadPublishSchedule(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if existingPath != "" {
		if err := s.deletePublishScheduleFile(s.commitContext(r), existingPath, "cms: cancel scheduled publish"); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"schedule": &PublishSchedule{Active: false},
	})
}

func (s *cmsServer) checkAndExecuteScheduledPublish(ctx context.Context) (*gitstore.PullRequest, bool, error) {
	now := s.nowUTC()
	if isRemoteGitStore(s.store) {
		if cached, loadedAt, ok := s.getCachedPublishSchedule(); ok && now.Sub(loadedAt) < remoteScheduleRefreshInterval {
			if !cached.Active {
				return nil, false, nil
			}
			if due, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(cached.PublishAt)); err == nil && due.After(now) {
				return nil, false, nil
			}
		}
	}

	s.publishMu.Lock()
	defer s.publishMu.Unlock()

	sched, existingPath, _, err := s.loadPublishSchedule(ctx)
	if err != nil {
		return nil, false, err
	}
	if !sched.Active || existingPath == "" {
		return nil, false, nil
	}

	now = s.nowUTC()
	publishAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(sched.PublishAt))
	if err != nil {
		failed := *sched
		failed.Active = false
		failed.Status = "failed"
		failed.LastAttemptAt = now.Format(time.RFC3339)
		failed.LastError = "invalid publish_at timestamp"
		if raw, mErr := yaml.Marshal(&failed); mErr == nil {
			_ = s.store.SaveFile(ctx, s.draftBranch, existingPath, raw, "cms: mark invalid publish schedule failed")
		}
		s.setCachedPublishSchedule(&failed, now)
		return nil, false, fmt.Errorf("invalid publish_at timestamp %q: %w", sched.PublishAt, err)
	}
	if publishAt.After(now) {
		return nil, false, nil
	}

	diff, err := s.filteredCMSDiffFiles(ctx)
	if err != nil {
		return nil, false, err
	}
	if len(diff.Files) == 0 {
		if delErr := s.deletePublishScheduleFile(ctx, existingPath, "cms: clear scheduled publish (no pending changes)"); delErr != nil {
			return nil, false, delErr
		}
		log.Printf("publish-scheduler: cleared due schedule for %s (no pending changes)", sched.PublishAt)
		return nil, false, nil
	}

	execCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
	defer cancel()
	if strings.TrimSpace(sched.ScheduledBy) != "" {
		execCtx = gitstore.WithAuthor(execCtx, gitstore.CommitAuthor{
			Name:  sched.ScheduledName,
			Email: sched.ScheduledBy,
		})
	}

	title := strings.TrimSpace(sched.Title)
	if title == "" {
		title = fmt.Sprintf("CMS Publish: %s -> %s", s.draftBranch, s.liveBranch)
	}
	var attribution string
	if strings.TrimSpace(sched.ScheduledBy) != "" {
		attribution = fmt.Sprintf("Scheduled by %s for %s", strings.TrimSpace(sched.ScheduledBy), sched.PublishAt)
	} else {
		attribution = fmt.Sprintf("Scheduled publish for %s", sched.PublishAt)
	}
	body := strings.TrimSpace(sched.Body)
	if body == "" {
		body = attribution
	} else {
		body = body + "\n\n" + attribution
	}

	if err := s.deletePublishScheduleFile(execCtx, existingPath, "cms: execute scheduled publish"); err != nil {
		return nil, false, err
	}

	pr, err := s.store.CreateAndMergePR(execCtx, s.draftBranch, s.liveBranch, title, body)
	if err != nil {
		failed := *sched
		failed.Active = false
		failed.Status = "failed"
		failed.LastAttemptAt = s.nowUTC().Format(time.RFC3339)
		failed.LastError = err.Error()
		if raw, mErr := yaml.Marshal(&failed); mErr == nil {
			if saveErr := s.store.SaveFile(execCtx, s.draftBranch, existingPath, raw, "cms: record failed scheduled publish"); saveErr != nil {
				log.Printf("publish-scheduler: failed to persist failure state: %v", saveErr)
				s.invalidatePublishScheduleCache()
			} else {
				s.setCachedPublishSchedule(&failed, s.nowUTC())
			}
		} else {
			s.invalidatePublishScheduleCache()
		}
		log.Printf("publish-scheduler: scheduled publish failed for %s: %v", sched.PublishAt, err)
		return nil, false, err
	}

	prNum := 0
	if pr != nil {
		prNum = pr.Number
	}
	log.Printf("publish-scheduler: executed scheduled publish (PR #%d, scheduled for %s)", prNum, sched.PublishAt)
	return pr, true, nil
}

func (s *cmsServer) startPublishSchedulerLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = defaultPublishSchedulePollInterval
	}
	wakeCh := s.ensureScheduleWakeCh()
	s.startBackgroundTask(func() {
		runCheck := func() {
			checkCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			if _, _, err := s.checkAndExecuteScheduledPublish(checkCtx); err != nil {
				log.Printf("publish-scheduler: check error: %v", err)
			}
		}

		runCheck()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runCheck()
			case <-wakeCh:
				runCheck()
			}
		}
	})
}
