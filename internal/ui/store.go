package ui

import (
	"sort"
	"sync"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	coordinationv1 "k8s.io/api/coordination/v1"
)

const (
	staleAfter      = 30 * time.Second
	watchClearAfter = 90 * time.Second
)

// Store holds the last stripped objects and the health of the watches.
type Store struct {
	mu sync.RWMutex

	runbooks   map[string]*v1alpha1.Runbook
	executions map[string]*v1alpha1.RunbookExecution

	ready           bool
	lastUpdate      time.Time
	watchErrorSince time.Time
	lastWatchError  time.Time
	apiFailedAt     time.Time
	lease           *coordinationv1.Lease
	leaseReadAt     time.Time
	leaseFailedAt   time.Time
	leaseReadError  bool
}

// Snapshot is a consistent copy of the store for one page render.
type Snapshot struct {
	Runbooks       []*v1alpha1.Runbook
	Executions     []*v1alpha1.RunbookExecution
	Ready          bool
	LastUpdate     time.Time
	Stale          bool
	Lease          *coordinationv1.Lease
	LeaseReadError bool
}

func NewStore() *Store {
	return &Store{
		runbooks:   map[string]*v1alpha1.Runbook{},
		executions: map[string]*v1alpha1.RunbookExecution{},
	}
}

func (s *Store) PutRunbook(rb *v1alpha1.Runbook) {
	copied := rb.DeepCopy()
	StripRunbook(copied)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runbooks[copied.Name] = copied
}

func (s *Store) DeleteRunbook(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.runbooks, name)
}

func (s *Store) PutExecution(exec *v1alpha1.RunbookExecution) {
	copied := exec.DeepCopy()
	StripExecution(copied)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.executions[copied.Name] = copied
}

func (s *Store) DeleteExecution(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.executions, name)
}

func (s *Store) MarkReady(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ready = true
	s.lastUpdate = now
}

// NoteWatchError records a watch failure. Events do not clear it.
func (s *Store) NoteWatchError(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastWatchError.IsZero() || now.Sub(s.lastWatchError) >= watchClearAfter {
		s.watchErrorSince = now
	}
	s.lastWatchError = now
}

func (s *Store) MarkAPIFailed(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.apiFailedAt.IsZero() {
		s.apiFailedAt = now
	}
}

func (s *Store) MarkAPIOK(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apiFailedAt = time.Time{}
	if s.lastWatchError.IsZero() || now.Sub(s.lastWatchError) >= watchClearAfter {
		s.lastUpdate = now
	}
}

func (s *Store) SetLease(lease *coordinationv1.Lease, now time.Time, readErr bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leaseReadError = readErr
	if readErr {
		if s.leaseFailedAt.IsZero() {
			s.leaseFailedAt = now
		}
		return
	}
	s.leaseFailedAt = time.Time{}
	s.leaseReadAt = now
	if lease == nil {
		s.lease = nil
		return
	}
	s.lease = lease.DeepCopy()
}

func (s *Store) Ready() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ready
}

func (s *Store) Snapshot(now time.Time) Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := Snapshot{
		Ready:          s.ready,
		LastUpdate:     s.lastUpdate,
		LeaseReadError: s.leaseReadError,
		Stale:          stale(s.apiFailedAt, now) || stale(s.leaseFailedAt, now) || watchStale(s.watchErrorSince, s.lastWatchError, now),
	}
	if s.lease != nil {
		out.Lease = s.lease.DeepCopy()
	}
	out.Runbooks = make([]*v1alpha1.Runbook, 0, len(s.runbooks))
	for _, rb := range s.runbooks {
		out.Runbooks = append(out.Runbooks, rb.DeepCopy())
	}
	sort.Slice(out.Runbooks, func(i, j int) bool { return out.Runbooks[i].Name < out.Runbooks[j].Name })
	out.Executions = make([]*v1alpha1.RunbookExecution, 0, len(s.executions))
	for _, exec := range s.executions {
		out.Executions = append(out.Executions, exec.DeepCopy())
	}
	sortExecutions(out.Executions)
	return out
}

func stale(failedAt, now time.Time) bool {
	return !failedAt.IsZero() && !now.Before(failedAt.Add(staleAfter))
}

func watchStale(since, last, now time.Time) bool {
	if last.IsZero() || now.Sub(last) >= watchClearAfter {
		return false
	}
	return last.Sub(since) >= staleAfter
}

func sortExecutions(items []*v1alpha1.RunbookExecution) {
	sort.Slice(items, func(i, j int) bool {
		ti := items[i].CreationTimestamp.Time
		tj := items[j].CreationTimestamp.Time
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return items[i].Name < items[j].Name
	})
}
