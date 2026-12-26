package main

import (
	"buddha-cms/internal/content"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

const (
	defaultPresenceTTL       = 45 * time.Second
	defaultKeepaliveInterval = 20 * time.Second
	maxPresenceNameLen       = 64
	maxPresenceFieldLen      = 128
	maxResourceKeyLen        = 256
	maxClientIDLen           = 128
	collabEventBufferSize    = 64
	maxCollabSubscribers     = 256
	maxCollabSubsPerUser     = 16
	maxCollabPresence        = 512
	maxCollabLocks           = 512
)

var errCollabCapacityExceeded = errors.New("collaboration capacity limit reached")

func presenceMapKey(userID, clientID string) string {
	if userID != "" {
		return userID + "\x00" + clientID
	}
	return clientID
}

func isSameLockHolder(lk *ResourceLock, clientID, userID string) bool {
	if lk == nil || lk.HolderClientID != clientID {
		return false
	}
	if lk.HolderUserID != "" && userID != "" {
		return lk.HolderUserID == userID
	}
	return true
}

// PresenceEntry describes an active browser tab viewing or editing a CMS resource.
type PresenceEntry struct {
	ClientID string    `json:"client_id"`
	UserID   string    `json:"user_id"`
	Name     string    `json:"name"`
	Email    string    `json:"email,omitempty"`
	Resource string    `json:"resource"`
	Field    string    `json:"field,omitempty"`
	Mode     string    `json:"mode"` // "viewing" or "editing"
	Dirty    bool      `json:"dirty,omitempty"`
	Since    string    `json:"since"`
	LastSeen time.Time `json:"-"`
}

// ResourceLock represents an advisory soft lock held by a single active tab.
type ResourceLock struct {
	Resource       string    `json:"resource"`
	HolderClientID string    `json:"holder_client_id"`
	HolderUserID   string    `json:"holder_user_id"`
	HolderName     string    `json:"holder_name"`
	HolderEmail    string    `json:"holder_email,omitempty"`
	AcquiredAt     string    `json:"acquired_at"`
	ExpiresAt      string    `json:"expires_at"`
	ExpiresAtTime  time.Time `json:"-"`
}

// ResourceUpdateEvent notifies connected tabs when a resource changes via UI, MCP, restore, revert, or git-sync.
type ResourceUpdateEvent struct {
	Resource  string `json:"resource"`
	SHA       string `json:"sha,omitempty"`
	Author    string `json:"author,omitempty"`
	Source    string `json:"source"`
	Deleted   bool   `json:"deleted,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// LockTakenEvent notifies the previous holder that another editor took over the advisory lock.
type LockTakenEvent struct {
	Resource string       `json:"resource"`
	ByName   string       `json:"by_name"`
	ByEmail  string       `json:"by_email,omitempty"`
	ByUserID string       `json:"by_user_id"`
	Lock     ResourceLock `json:"lock"`
}

type collabEvent struct {
	Type         string // "presence", "lock", "lock_taken", "resource_updated"
	Resource     string // resource key for permission filtering (empty only for internal events)
	TargetID     string // if non-empty, deliver only to this client_id
	TargetUserID string // if non-empty, restrict targeted delivery to this user_id
	Payload      any
}

type collabSubscriber struct {
	id         uint64
	clientID   string
	userID     string
	claims     map[string]any
	ch         chan collabEvent
	canObserve func(resource string) bool
}

type collabHub struct {
	mu                sync.RWMutex
	nextSubID         uint64
	subs              map[uint64]*collabSubscriber
	presence          map[string]*PresenceEntry // keyed by user_id\x00client_id (or client_id when user_id empty)
	locks             map[string]*ResourceLock  // keyed by resource
	done              chan struct{}
	closeOnce         sync.Once
	presenceTTL       time.Duration
	keepaliveInterval time.Duration
	nowFn             func() time.Time
}

func newCollabHub() *collabHub {
	return newCollabHubWithOptions(defaultPresenceTTL, defaultKeepaliveInterval, time.Now)
}

func newCollabHubWithOptions(presenceTTL, keepaliveInterval time.Duration, nowFn func() time.Time) *collabHub {
	if presenceTTL <= 0 {
		presenceTTL = defaultPresenceTTL
	}
	if keepaliveInterval <= 0 {
		keepaliveInterval = defaultKeepaliveInterval
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	h := &collabHub{
		subs:              make(map[uint64]*collabSubscriber),
		presence:          make(map[string]*PresenceEntry),
		locks:             make(map[string]*ResourceLock),
		done:              make(chan struct{}),
		presenceTTL:       presenceTTL,
		keepaliveInterval: keepaliveInterval,
		nowFn:             nowFn,
	}
	reapInterval := presenceTTL / 3
	if reapInterval > 10*time.Second {
		reapInterval = 10 * time.Second
	}
	if reapInterval < 25*time.Millisecond {
		reapInterval = 25 * time.Millisecond
	}
	go h.reapLoop(reapInterval)
	return h
}

func (h *collabHub) Close() {
	if h == nil {
		return
	}
	h.closeOnce.Do(func() {
		close(h.done)
	})
}

func (h *collabHub) reapLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-h.done:
			return
		case <-ticker.C:
			h.reapExpired()
		}
	}
}

func (h *collabHub) reapExpired() {
	now := h.nowFn()
	var events []collabEvent

	h.mu.Lock()
	affectedResources := make(map[string]struct{})
	for cid, entry := range h.presence {
		if now.Sub(entry.LastSeen) > h.presenceTTL {
			affectedResources[entry.Resource] = struct{}{}
			delete(h.presence, cid)
		}
	}
	for res, lk := range h.locks {
		if !lk.ExpiresAtTime.After(now) {
			delete(h.locks, res)
			events = append(events, collabEvent{
				Type:     "lock",
				Resource: res,
				Payload: map[string]any{
					"resource": res,
					"lock":     nil,
				},
			})
		}
	}
	for res := range affectedResources {
		events = append(events, h.buildPresenceEventLocked(res))
	}
	subs := h.snapshotSubsLocked()
	h.mu.Unlock()

	h.dispatch(subs, events)
}

func (h *collabHub) Subscribe(clientID string, claims map[string]any, canObserve func(resource string) bool) (*collabSubscriber, func()) {
	sub, unsub, _ := h.SubscribeOwned(clientID, "", claims, canObserve)
	return sub, unsub
}

func (h *collabHub) SubscribeOwned(clientID, userID string, claims map[string]any, canObserve func(resource string) bool) (*collabSubscriber, func(), error) {
	sub := &collabSubscriber{
		clientID:   clientID,
		userID:     userID,
		claims:     claims,
		ch:         make(chan collabEvent, collabEventBufferSize),
		canObserve: canObserve,
	}
	h.mu.Lock()
	if len(h.subs) >= maxCollabSubscribers {
		h.mu.Unlock()
		return nil, func() {}, errCollabCapacityExceeded
	}
	if userID != "" {
		userCount := 0
		for _, other := range h.subs {
			if other.userID == userID {
				userCount++
			}
		}
		if userCount >= maxCollabSubsPerUser {
			h.mu.Unlock()
			return nil, func() {}, errCollabCapacityExceeded
		}
	}
	h.nextSubID++
	sub.id = h.nextSubID
	h.subs[sub.id] = sub
	h.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			var shouldLeave bool
			h.mu.Lock()
			delete(h.subs, sub.id)
			if clientID != "" {
				stillConnected := false
				for _, other := range h.subs {
					if other.clientID == clientID && other.userID == userID {
						stillConnected = true
						break
					}
				}
				shouldLeave = !stillConnected
			}
			h.mu.Unlock()

			if shouldLeave {
				if userID != "" {
					h.LeaveOwned(clientID, userID)
				} else {
					h.Leave(clientID)
				}
			}
		})
	}
	return sub, unsubscribe, nil
}

func (h *collabHub) snapshotSubsLocked() []*collabSubscriber {
	if len(h.subs) == 0 {
		return nil
	}
	out := make([]*collabSubscriber, 0, len(h.subs))
	for _, s := range h.subs {
		out = append(out, s)
	}
	return out
}

func (h *collabHub) buildPresenceEventLocked(resource string) collabEvent {
	entries := make([]PresenceEntry, 0)
	for _, e := range h.presence {
		if e.Resource == resource {
			entries = append(entries, *e)
		}
	}
	return collabEvent{
		Type:     "presence",
		Resource: resource,
		Payload: map[string]any{
			"resource": resource,
			"entries":  entries,
		},
	}
}

func (h *collabHub) dispatch(subs []*collabSubscriber, events []collabEvent) {
	if len(subs) == 0 || len(events) == 0 {
		return
	}
	for _, evt := range events {
		for _, sub := range subs {
			if evt.TargetID != "" {
				if sub.clientID != evt.TargetID {
					continue
				}
				if evt.TargetUserID != "" && sub.userID != "" && sub.userID != evt.TargetUserID {
					continue
				}
			}
			if evt.Resource != "" && sub.canObserve != nil && !sub.canObserve(evt.Resource) {
				continue
			}
			select {
			case sub.ch <- evt:
			default:
				// Drop event for slow consumers rather than blocking saves/heartbeats.
			}
		}
	}
}

func (h *collabHub) pruneExpiredLocked(now time.Time, events *[]collabEvent) {
	affectedResources := make(map[string]struct{})
	for key, entry := range h.presence {
		if now.Sub(entry.LastSeen) > h.presenceTTL {
			affectedResources[entry.Resource] = struct{}{}
			delete(h.presence, key)
		}
	}
	for res, lk := range h.locks {
		if !lk.ExpiresAtTime.After(now) {
			delete(h.locks, res)
			if events != nil {
				*events = append(*events, collabEvent{
					Type:     "lock",
					Resource: res,
					Payload: map[string]any{
						"resource": res,
						"lock":     nil,
					},
				})
			}
		}
	}
	if events != nil {
		for res := range affectedResources {
			*events = append(*events, h.buildPresenceEventLocked(res))
		}
	}
}

// UpsertPresence updates a tab's active resource, field focus, mode, and dirty state.
// Automatically releases any lock on the previous resource and acquires an advisory
// lock when mode == "editing" (or dirty == true) and the resource is unlocked.
func (h *collabHub) UpsertPresence(entry PresenceEntry) *ResourceLock {
	now := h.nowFn()
	if entry.Mode != "editing" {
		if entry.Dirty {
			entry.Mode = "editing"
		} else {
			entry.Mode = "viewing"
		}
	}
	entry.LastSeen = now

	var events []collabEvent
	var activeLock *ResourceLock
	pKey := presenceMapKey(entry.UserID, entry.ClientID)

	h.mu.Lock()
	var oldResource string
	prev, existed := h.presence[pKey]
	if existed {
		oldResource = prev.Resource
		if prev.Resource == entry.Resource && prev.Since != "" {
			entry.Since = prev.Since
		}
	} else if len(h.presence) >= maxCollabPresence {
		h.pruneExpiredLocked(now, &events)
		if len(h.presence) >= maxCollabPresence {
			if existingLock, ok := h.locks[entry.Resource]; ok && existingLock.ExpiresAtTime.After(now) {
				lkCopy := *existingLock
				activeLock = &lkCopy
			}
			subs := h.snapshotSubsLocked()
			h.mu.Unlock()
			h.dispatch(subs, events)
			return activeLock
		}
	}
	if entry.Since == "" {
		entry.Since = now.UTC().Format(time.RFC3339)
	}

	copied := entry
	h.presence[pKey] = &copied

	// If the tab moved away from a previous resource, update its presence and release any lock it held there.
	if oldResource != "" && oldResource != entry.Resource {
		events = append(events, h.buildPresenceEventLocked(oldResource))
		if lk, ok := h.locks[oldResource]; ok && isSameLockHolder(lk, entry.ClientID, entry.UserID) {
			delete(h.locks, oldResource)
			events = append(events, collabEvent{
				Type:     "lock",
				Resource: oldResource,
				Payload: map[string]any{
					"resource": oldResource,
					"lock":     nil,
				},
			})
		}
	}

	// Clean up expired lock on the target resource.
	if lk, ok := h.locks[entry.Resource]; ok && !lk.ExpiresAtTime.After(now) {
		delete(h.locks, entry.Resource)
		events = append(events, collabEvent{
			Type:     "lock",
			Resource: entry.Resource,
			Payload: map[string]any{
				"resource": entry.Resource,
				"lock":     nil,
			},
		})
	}

	existingLock := h.locks[entry.Resource]
	if entry.Mode == "editing" || entry.Dirty {
		if existingLock == nil {
			if len(h.locks) >= maxCollabLocks {
				h.pruneExpiredLocked(now, &events)
			}
			if len(h.locks) < maxCollabLocks {
				lk := &ResourceLock{
					Resource:       entry.Resource,
					HolderClientID: entry.ClientID,
					HolderUserID:   entry.UserID,
					HolderName:     entry.Name,
					HolderEmail:    entry.Email,
					AcquiredAt:     now.UTC().Format(time.RFC3339),
					ExpiresAt:      now.Add(h.presenceTTL).UTC().Format(time.RFC3339),
					ExpiresAtTime:  now.Add(h.presenceTTL),
				}
				h.locks[entry.Resource] = lk
				existingLock = lk
				events = append(events, collabEvent{
					Type:     "lock",
					Resource: entry.Resource,
					Payload: map[string]any{
						"resource": entry.Resource,
						"lock":     *lk,
					},
				})
			}
		} else if isSameLockHolder(existingLock, entry.ClientID, entry.UserID) {
			existingLock.HolderName = entry.Name
			existingLock.HolderEmail = entry.Email
			existingLock.ExpiresAtTime = now.Add(h.presenceTTL)
			existingLock.ExpiresAt = existingLock.ExpiresAtTime.UTC().Format(time.RFC3339)
		}
	} else if existingLock != nil && isSameLockHolder(existingLock, entry.ClientID, entry.UserID) {
		// Downgraded from editing -> viewing: release if not dirty so others can edit cleanly.
		delete(h.locks, entry.Resource)
		existingLock = nil
		events = append(events, collabEvent{
			Type:     "lock",
			Resource: entry.Resource,
			Payload: map[string]any{
				"resource": entry.Resource,
				"lock":     nil,
			},
		})
	}

	if existingLock != nil {
		lkCopy := *existingLock
		activeLock = &lkCopy
	}

	events = append(events, h.buildPresenceEventLocked(entry.Resource))
	subs := h.snapshotSubsLocked()
	h.mu.Unlock()

	h.dispatch(subs, events)
	return activeLock
}

// Leave removes a tab's presence and releases any advisory lock it holds.
func (h *collabHub) Leave(clientID string) {
	if clientID == "" {
		return
	}
	var events []collabEvent

	h.mu.Lock()
	affectedResources := make(map[string]struct{})
	for key, prev := range h.presence {
		if prev.ClientID == clientID {
			affectedResources[prev.Resource] = struct{}{}
			delete(h.presence, key)
		}
	}
	for res := range affectedResources {
		events = append(events, h.buildPresenceEventLocked(res))
	}
	for res, lk := range h.locks {
		if lk.HolderClientID == clientID {
			delete(h.locks, res)
			events = append(events, collabEvent{
				Type:     "lock",
				Resource: res,
				Payload: map[string]any{
					"resource": res,
					"lock":     nil,
				},
			})
		}
	}
	subs := h.snapshotSubsLocked()
	h.mu.Unlock()

	h.dispatch(subs, events)
}

// LeaveOwned removes a tab's presence and releases any advisory lock it holds only when owned by userID.
func (h *collabHub) LeaveOwned(clientID, userID string) {
	if clientID == "" || userID == "" {
		return
	}
	var events []collabEvent
	pKey := presenceMapKey(userID, clientID)

	h.mu.Lock()
	var oldResource string
	if prev, ok := h.presence[pKey]; ok && prev.UserID == userID {
		oldResource = prev.Resource
		delete(h.presence, pKey)
	}
	if oldResource != "" {
		events = append(events, h.buildPresenceEventLocked(oldResource))
	}
	for res, lk := range h.locks {
		if lk.HolderClientID == clientID && lk.HolderUserID == userID {
			delete(h.locks, res)
			events = append(events, collabEvent{
				Type:     "lock",
				Resource: res,
				Payload: map[string]any{
					"resource": res,
					"lock":     nil,
				},
			})
		}
	}
	subs := h.snapshotSubsLocked()
	h.mu.Unlock()

	if len(events) > 0 {
		h.dispatch(subs, events)
	}
}

// Takeover transfers the advisory lock on resource to requester and emits lock_taken to the prior holder.
func (h *collabHub) Takeover(resource string, requester PresenceEntry) (ResourceLock, string) {
	now := h.nowFn()
	var events []collabEvent
	var prevHolder, prevHolderUserID string
	pKey := presenceMapKey(requester.UserID, requester.ClientID)

	h.mu.Lock()
	if existing, ok := h.locks[resource]; ok && existing.ExpiresAtTime.After(now) && !isSameLockHolder(existing, requester.ClientID, requester.UserID) {
		prevHolder = existing.HolderClientID
		prevHolderUserID = existing.HolderUserID
	}

	newLock := ResourceLock{
		Resource:       resource,
		HolderClientID: requester.ClientID,
		HolderUserID:   requester.UserID,
		HolderName:     requester.Name,
		HolderEmail:    requester.Email,
		AcquiredAt:     now.UTC().Format(time.RFC3339),
		ExpiresAt:      now.Add(h.presenceTTL).UTC().Format(time.RFC3339),
		ExpiresAtTime:  now.Add(h.presenceTTL),
	}
	lkCopy := newLock
	if _, exists := h.locks[resource]; !exists && len(h.locks) >= maxCollabLocks {
		h.pruneExpiredLocked(now, &events)
	}
	h.locks[resource] = &lkCopy

	requester.Resource = resource
	requester.Mode = "editing"
	requester.LastSeen = now
	if prev, ok := h.presence[pKey]; ok && prev.Resource == resource && prev.Since != "" {
		requester.Since = prev.Since
	}
	if requester.Since == "" {
		requester.Since = now.UTC().Format(time.RFC3339)
	}
	reqCopy := requester
	if _, exists := h.presence[pKey]; !exists && len(h.presence) >= maxCollabPresence {
		h.pruneExpiredLocked(now, &events)
	}
	h.presence[pKey] = &reqCopy

	events = append(events,
		collabEvent{
			Type:     "lock",
			Resource: resource,
			Payload: map[string]any{
				"resource": resource,
				"lock":     newLock,
			},
		},
		h.buildPresenceEventLocked(resource),
	)
	if prevHolder != "" {
		events = append(events, collabEvent{
			Type:         "lock_taken",
			Resource:     resource,
			TargetID:     prevHolder,
			TargetUserID: prevHolderUserID,
			Payload: LockTakenEvent{
				Resource: resource,
				ByName:   requester.Name,
				ByEmail:  requester.Email,
				ByUserID: requester.UserID,
				Lock:     newLock,
			},
		})
	}
	subs := h.snapshotSubsLocked()
	h.mu.Unlock()

	h.dispatch(subs, events)
	return newLock, prevHolder
}

// BroadcastResourceUpdate sends a resource_updated event to all permitted subscribers.
func (h *collabHub) BroadcastResourceUpdate(evt ResourceUpdateEvent) {
	if h == nil || strings.TrimSpace(evt.Resource) == "" {
		return
	}
	if evt.UpdatedAt == "" {
		evt.UpdatedAt = h.nowFn().UTC().Format(time.RFC3339)
	}
	h.mu.RLock()
	subs := h.snapshotSubsLocked()
	h.mu.RUnlock()

	h.dispatch(subs, []collabEvent{{
		Type:     "resource_updated",
		Resource: evt.Resource,
		Payload:  evt,
	}})
}

// Snapshot returns current non-expired presence entries and locks filtered by canObserve.
func (h *collabHub) Snapshot(canObserve func(resource string) bool) (map[string][]PresenceEntry, map[string]ResourceLock) {
	now := h.nowFn()
	presenceOut := make(map[string][]PresenceEntry)
	locksOut := make(map[string]ResourceLock)

	h.mu.RLock()
	rawPresence := make([]PresenceEntry, 0, len(h.presence))
	for _, e := range h.presence {
		if now.Sub(e.LastSeen) <= h.presenceTTL {
			rawPresence = append(rawPresence, *e)
		}
	}
	rawLocks := make([]ResourceLock, 0, len(h.locks))
	for _, lk := range h.locks {
		if lk.ExpiresAtTime.After(now) {
			rawLocks = append(rawLocks, *lk)
		}
	}
	h.mu.RUnlock()

	for _, e := range rawPresence {
		if canObserve != nil && !canObserve(e.Resource) {
			continue
		}
		presenceOut[e.Resource] = append(presenceOut[e.Resource], e)
	}
	for _, lk := range rawLocks {
		if canObserve != nil && !canObserve(lk.Resource) {
			continue
		}
		locksOut[lk.Resource] = lk
	}
	return presenceOut, locksOut
}

func sanitizeBoundedString(raw string, maxLen int) string {
	s := strings.TrimSpace(raw)
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, s)
	if len(s) > maxLen {
		s = s[:maxLen]
	}
	return strings.TrimSpace(s)
}

func normalizeResourceKey(raw string) (string, bool) {
	res := sanitizeBoundedString(raw, maxResourceKeyLen)
	if res == "" {
		return "", false
	}
	if strings.Contains(res, "..") || strings.Contains(res, "\\") {
		return "", false
	}
	switch {
	case strings.HasPrefix(res, "entity:"):
		rest := strings.TrimPrefix(res, "entity:")
		typ, slug, ok := strings.Cut(rest, "/")
		if !ok || strings.TrimSpace(typ) == "" || strings.TrimSpace(slug) == "" || strings.Contains(slug, "/") {
			return "", false
		}
		return "entity:" + strings.TrimSpace(typ) + "/" + strings.TrimSpace(slug), true
	case strings.HasPrefix(res, "studio:schema/"):
		name := strings.TrimPrefix(res, "studio:schema/")
		if name == "" || strings.Contains(name, "/") {
			return "", false
		}
		return "studio:schema/" + name, true
	case strings.HasPrefix(res, "studio:template/"):
		p := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(res, "studio:template/")), "/")
		if p == "" || p == "." {
			return "", false
		}
		return "studio:template/" + p, true
	case strings.HasPrefix(res, "studio:component/"):
		p := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(res, "studio:component/")), "/")
		if p == "" || p == "." {
			return "", false
		}
		return "studio:component/" + p, true
	case strings.HasPrefix(res, "studio:css/"):
		p := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(res, "studio:css/")), "/")
		if p == "" || p == "." {
			return "", false
		}
		return "studio:css/" + p, true
	case strings.HasPrefix(res, "form:"):
		id := strings.TrimPrefix(res, "form:")
		if id == "" || strings.Contains(id, "/") {
			return "", false
		}
		return "form:" + id, true
	default:
		return "", false
	}
}

func (s *cmsServer) resolveCollabIdentity(r *http.Request, clientID, fallbackName string) (userID, name, email string) {
	if s.auth != nil && s.auth.Enabled() {
		if sess, ok := s.auth.CurrentSession(r); ok && sess != nil {
			userID = strings.TrimSpace(sess.Sub)
			email = strings.TrimSpace(sess.Email)
			name = strings.TrimSpace(sess.Name)
			if name == "" {
				name = email
			}
			if name == "" {
				name = userID
			}
			if userID == "" {
				userID = email
			}
			return userID, name, email
		}
	}
	name = sanitizeBoundedString(fallbackName, maxPresenceNameLen)
	if name == "" {
		name = "Editor"
	}
	return "anon:" + clientID, name, ""
}

func (s *cmsServer) checkSchemaAccessByClaims(ctx context.Context, claims map[string]any, entityType string, requireWrite bool) (bool, error) {
	if s.auth == nil || !s.auth.Enabled() {
		return true, nil
	}
	schemas, err := s.loadDraftSchemas(ctx)
	if err != nil {
		return false, err
	}
	sc := content.FindSchema(schemas, entityType)
	if sc == nil {
		return false, nil
	}
	if !hasAssignedRoles(claims) {
		return false, nil
	}
	perms, err := s.loadAdminPermissions(ctx)
	if err != nil {
		return false, err
	}
	return content.AllowContentTypeAccess(perms, sc, claims, requireWrite), nil
}

func (s *cmsServer) canObserveResource(ctx context.Context, claims map[string]any, resource string) bool {
	if s.auth == nil || !s.auth.Enabled() {
		return true
	}
	switch {
	case strings.HasPrefix(resource, "entity:"):
		rest := strings.TrimPrefix(resource, "entity:")
		entityType, _, ok := strings.Cut(rest, "/")
		if !ok || entityType == "" {
			return false
		}
		allowed, err := s.checkSchemaAccessByClaims(ctx, claims, entityType, false)
		return err == nil && allowed
	case strings.HasPrefix(resource, "studio:"), strings.HasPrefix(resource, "form:"):
		return true
	default:
		return false
	}
}

func (s *cmsServer) canWriteResource(ctx context.Context, claims map[string]any, resource string) (bool, error) {
	if s.auth == nil || !s.auth.Enabled() {
		return true, nil
	}
	switch {
	case strings.HasPrefix(resource, "entity:"):
		rest := strings.TrimPrefix(resource, "entity:")
		entityType, _, ok := strings.Cut(rest, "/")
		if !ok || entityType == "" {
			return false, nil
		}
		return s.checkSchemaAccessByClaims(ctx, claims, entityType, true)
	case strings.HasPrefix(resource, "studio:schema/"):
		perms, err := s.loadAdminPermissions(ctx)
		if err != nil {
			return false, err
		}
		return perms.AllowSection("schemas", claims), nil
	case strings.HasPrefix(resource, "studio:template/"):
		perms, err := s.loadAdminPermissions(ctx)
		if err != nil {
			return false, err
		}
		return perms.AllowSection("templates", claims), nil
	case strings.HasPrefix(resource, "studio:css/"):
		perms, err := s.loadAdminPermissions(ctx)
		if err != nil {
			return false, err
		}
		return perms.AllowSection("css", claims), nil
	case strings.HasPrefix(resource, "studio:component/"):
		p := strings.TrimPrefix(resource, "studio:component/")
		section := "templates"
		if strings.HasPrefix(p, "site/widgets/") || strings.HasSuffix(strings.ToLower(p), ".ts") {
			section = "widgets"
		}
		perms, err := s.loadAdminPermissions(ctx)
		if err != nil {
			return false, err
		}
		return s.allowSectionWithPerms(perms, section, claims), nil
	case strings.HasPrefix(resource, "form:"):
		perms, err := s.loadAdminPermissions(ctx)
		if err != nil {
			return false, err
		}
		return perms.AllowSection("forms", claims), nil
	default:
		return false, nil
	}
}

func (s *cmsServer) emitResourceUpdate(r *http.Request, resource, sha, source string, deleted bool) {
	if s.collab == nil {
		return
	}
	norm, ok := normalizeResourceKey(resource)
	if !ok {
		return
	}
	var author string
	if r != nil && s.auth != nil && s.auth.Enabled() {
		if sess, ok := s.auth.CurrentSession(r); ok && sess != nil {
			author = strings.TrimSpace(sess.Name)
			if author == "" {
				author = strings.TrimSpace(sess.Email)
			}
		}
	}
	s.collab.BroadcastResourceUpdate(ResourceUpdateEvent{
		Resource: norm,
		SHA:      strings.TrimSpace(sha),
		Author:   author,
		Source:   source,
		Deleted:  deleted,
	})
}

func writeSSEEvent(w http.ResponseWriter, rc *http.ResponseController, eventName string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventName, data); err != nil {
		return err
	}
	return rc.Flush()
}

// handleAdminEvents serves the Server-Sent Events stream for real-time presence, soft locks, and resource updates.
func (s *cmsServer) handleAdminEvents(w http.ResponseWriter, r *http.Request) {
	if s.collab == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "collaboration hub disabled"})
		return
	}

	clientID := sanitizeBoundedString(r.URL.Query().Get("client_id"), maxClientIDLen)
	claims := s.userClaims(r)
	userID := ""
	if s.auth != nil && s.auth.Enabled() {
		userID, _, _ = s.resolveCollabIdentity(r, clientID, "")
	}

	canObserve := func(resource string) bool {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		return s.canObserveResource(ctx, claims, resource)
	}
	sessionValid := func() bool {
		if s.auth == nil || !s.auth.Enabled() {
			return true
		}
		_, ok := s.auth.CurrentSession(r)
		return ok
	}

	sub, unsubscribe, subErr := s.collab.SubscribeOwned(clientID, userID, claims, canObserve)
	if subErr != nil {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many active collaboration streams"})
		return
	}
	defer unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	rc := http.NewResponseController(w)
	if err := rc.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		// Non-fatal in test ResponseRecorders that don't support SetWriteDeadline.
	}

	presenceSnap, locksSnap := s.collab.Snapshot(canObserve)
	if err := writeSSEEvent(w, rc, "snapshot", map[string]any{
		"presence": presenceSnap,
		"locks":    locksSnap,
	}); err != nil {
		return
	}

	ticker := time.NewTicker(s.collab.keepaliveInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.collab.done:
			return
		case evt := <-sub.ch:
			if !sessionValid() {
				return
			}
			if err := writeSSEEvent(w, rc, evt.Type, evt.Payload); err != nil {
				return
			}
		case <-ticker.C:
			if !sessionValid() {
				return
			}
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}

// handleAdminPresence records a tab's active resource, field focus, mode, dirty state, or explicit leave.
func (s *cmsServer) handleAdminPresence(w http.ResponseWriter, r *http.Request) {
	if s.collab == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "collaboration hub disabled"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	defer r.Body.Close()

	var payload struct {
		ClientID    string `json:"client_id"`
		Action      string `json:"action"` // "update" (default) or "leave"
		Resource    string `json:"resource"`
		Field       string `json:"field"`
		Mode        string `json:"mode"` // "viewing" or "editing"
		Dirty       bool   `json:"dirty"`
		DisplayName string `json:"display_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	clientID := sanitizeBoundedString(payload.ClientID, maxClientIDLen)
	if clientID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client_id is required"})
		return
	}

	if strings.EqualFold(strings.TrimSpace(payload.Action), "leave") {
		if s.auth != nil && s.auth.Enabled() {
			userID, _, _ := s.resolveCollabIdentity(r, clientID, "")
			s.collab.LeaveOwned(clientID, userID)
		} else {
			s.collab.Leave(clientID)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	resource, ok := normalizeResourceKey(payload.Resource)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid resource key"})
		return
	}
	claims := s.userClaims(r)
	if !s.canObserveResource(r.Context(), claims, resource) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient claims for resource"})
		return
	}

	userID, name, email := s.resolveCollabIdentity(r, clientID, payload.DisplayName)
	mode := "viewing"
	dirty := payload.Dirty
	if strings.EqualFold(strings.TrimSpace(payload.Mode), "editing") || dirty {
		if canWrite, err := s.canWriteResource(r.Context(), claims, resource); err == nil && canWrite {
			mode = "editing"
		} else {
			dirty = false
		}
	}

	lock := s.collab.UpsertPresence(PresenceEntry{
		ClientID: clientID,
		UserID:   userID,
		Name:     name,
		Email:    email,
		Resource: resource,
		Field:    sanitizeBoundedString(payload.Field, maxPresenceFieldLen),
		Mode:     mode,
		Dirty:    dirty,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"lock": lock,
	})
}

// handleAdminPresenceTakeover transfers the advisory soft lock for a resource to the requesting tab.
func (s *cmsServer) handleAdminPresenceTakeover(w http.ResponseWriter, r *http.Request) {
	if s.collab == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "collaboration hub disabled"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	defer r.Body.Close()

	var payload struct {
		ClientID    string `json:"client_id"`
		Resource    string `json:"resource"`
		DisplayName string `json:"display_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	clientID := sanitizeBoundedString(payload.ClientID, maxClientIDLen)
	if clientID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client_id is required"})
		return
	}
	resource, ok := normalizeResourceKey(payload.Resource)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid resource key"})
		return
	}
	allowed, err := s.canWriteResource(r.Context(), s.userClaims(r), resource)
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	if !allowed {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient claims to take over editing this resource"})
		return
	}

	userID, name, email := s.resolveCollabIdentity(r, clientID, payload.DisplayName)
	newLock, _ := s.collab.Takeover(resource, PresenceEntry{
		ClientID: clientID,
		UserID:   userID,
		Name:     name,
		Email:    email,
		Resource: resource,
		Mode:     "editing",
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"lock": newLock,
	})
}
