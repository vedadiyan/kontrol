// Copyright (c) 2025 Pouya Vedadiyan. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package pipeline

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/vedadiyan/kontrol/internal/store"
)

type (
	// Rollback undoes what a service has done.
	Rollback struct {
		// Key is the name of the rollback in all pods.
		Key string
		// Flow contains the filters.
		Flow Filter
		// Body is set if the flow uses the body of the answer.
		Body bool
		// Services lists the filters whose answers the flow uses.
		Services []string
		// Vars lists the variables that the flow uses.
		Vars []string
		// AllVars is set if the flow can use every variable.
		AllVars bool
		// Types finds the types of answers, for a pod that takes over. It can be nil.
		Types Types
	}

	// Types finds types by their names.
	Types interface {
		// Message returns the type with a name, or nil.
		Message(name string) Message
	}

	// RollbackObserver gets the results of rollbacks.
	RollbackObserver interface {
		// RolledBack is called with the result of every rollback.
		RolledBack(id string, result RollbackResult, err error)
	}

	// RollbackPolicy describes how services are rolled back.
	RollbackPolicy struct {
		// Attempts is the number of times that a rollback is tried in a row.
		Attempts int
		// Interval is the pause after the first attempt. It doubles after each one.
		Interval time.Duration
		// Lease is the time after which another pod continues the work of a pod that has
		// ended.
		Lease time.Duration
		// MaxAge is the time after which a rollback is given up.
		MaxAge time.Duration
		// Observer gets the result of every rollback. It can be nil.
		Observer RollbackObserver
	}

	// RollbackResult says how a rollback has ended.
	RollbackResult string

	// saga is everything that has to be undone if a request fails. With a journal, it is
	// also stored outside of this process.
	saga struct {
		mut     sync.Mutex
		steps   []*step
		journal store.Journal
		id      string
		owner   string
		// revision is the last known revision of the record, or 0 if there is no record.
		revision uint64
		// lost is set if another pod has taken over the record.
		lost    bool
		created time.Time
		rounds  int
		// stop ends the renewal of the lease.
		stop  context.CancelFunc
		lease time.Duration
	}

	// step is a call that has to be undone.
	step struct {
		rollback *Rollback
		id       string
		response *Response
		request  *http.Request
		// pending is set until there is an answer.
		pending bool
		// saved is set if the record contains the step.
		saved bool
	}
)

const (
	// ROLLBACK_SUCCESS means that the service has undone its work.
	ROLLBACK_SUCCESS RollbackResult = "success"
	// ROLLBACK_RETRY means that the rollback will be tried again later.
	ROLLBACK_RETRY RollbackResult = "retry"
	// ROLLBACK_FAILURE means that the rollback was given up.
	ROLLBACK_FAILURE RollbackResult = "failure"

	// maxRollbackInterval is the longest pause between two attempts in a row.
	maxRollbackInterval = 5 * time.Second
	// maxRoundInterval is the longest pause between two rounds of attempts.
	maxRoundInterval = 5 * time.Minute
	// storeTimeout limits the time for each access to the store.
	storeTimeout = 3 * time.Second
)

// currentSaga returns the saga of a request.
func (s *State) currentSaga() *saga {
	s.mut.Lock()
	defer s.mut.Unlock()
	if s.saga == nil {
		s.saga = &saga{journal: s.Journal, lease: s.Policy.Lease, created: time.Now()}
	}
	return s.saga
}

// Prepare is called before a service that has a rollback. It makes sure that the
// record exists, so that nothing is done that could not be undone later. With pending,
// the step is added now, because the answer can be lost.
func (s *State) Prepare(ctx context.Context, id string, rollback *Rollback, pending bool, request *http.Request) error {
	current := s.currentSaga()
	current.mut.Lock()
	defer current.mut.Unlock()
	if pending {
		current.put(&step{rollback: rollback, id: id, response: new(Response), request: request.Clone(context.Background()), pending: true})
	} else if current.revision != 0 {
		return nil
	}
	return s.save(ctx, current)
}

// AddRollback adds the rollback of a service that has answered. It sees the answer as
// the latest response.
func (s *State) AddRollback(ctx context.Context, id string, rollback *Rollback, response *Response, request *http.Request) error {
	copied := response.Clone()
	if !rollback.Body {
		copied.Body = nil
	}
	current := s.currentSaga()
	current.mut.Lock()
	defer current.mut.Unlock()
	current.put(&step{rollback: rollback, id: id, response: copied, request: request.Clone(context.Background())})
	return s.save(ctx, current)
}

// DropRollback removes a step that was added by Prepare, because the service has
// refused the request. The record is changed later, since it does not matter if a
// service is asked to undo something that it has not done.
func (s *State) DropRollback(rollback *Rollback) {
	current := s.currentSaga()
	current.mut.Lock()
	defer current.mut.Unlock()
	current.steps = slices.DeleteFunc(current.steps, func(item *step) bool { return item.rollback == rollback && item.pending })
}

// put adds a step. It replaces an earlier attempt that has no answer.
func (s *saga) put(next *step) {
	s.steps = slices.DeleteFunc(s.steps, func(item *step) bool { return item.rollback == next.rollback && item.pending })
	s.steps = append(s.steps, next)
}

// save writes the record. The lock of the saga must be held.
func (s *State) save(ctx context.Context, current *saga) error {
	if current.journal == nil {
		return nil
	}
	if current.lost {
		return store.ErrConflict
	}
	data, err := s.encode(current)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if current.revision == 0 {
		err = current.create(ctx, data)
	} else {
		err = current.change(ctx, func() (uint64, error) {
			return current.journal.Update(ctx, current.id, data, current.revision)
		})
	}
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	for _, item := range current.steps {
		item.saved = true
	}
	return nil
}

// create stores the record for the first time, with a lease that is renewed until the
// end of the saga.
func (s *saga) create(ctx context.Context, data []byte) error {
	if s.id == "" {
		s.id, s.owner = rand.Text(), rand.Text()
	}
	if err := s.acquire(ctx); err != nil {
		return err
	}
	revision, err := s.journal.Create(ctx, s.id, data)
	if errors.Is(err, store.ErrConflict) {
		// An earlier attempt was successful, but its answer was lost.
		_, revision, err = s.journal.Get(ctx, s.id)
	}
	if err != nil {
		s.release(ctx)
		return err
	}
	s.revision = revision
	return nil
}

// acquire gets the lease and starts to renew it.
func (s *saga) acquire(ctx context.Context) error {
	ok, err := s.journal.Acquire(ctx, s.id, s.owner)
	if err != nil {
		return err
	}
	if !ok {
		// This can be the lease of an earlier attempt.
		if err := s.journal.Renew(ctx, s.id, s.owner); err != nil {
			return err
		}
	}
	s.renew()
	return nil
}

// renew extends the lease from time to time until release is called. If that fails for
// too long, another pod takes over, and the next change of the record shows that.
func (s *saga) renew() {
	if s.stop != nil {
		return
	}
	stopped, stop := context.WithCancel(context.Background())
	s.stop = stop
	id, owner := s.id, s.owner
	go func() {
		ticker := time.NewTicker(s.lease / 3)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				{
					ctx, cancel := context.WithTimeout(stopped, storeTimeout)
					_ = s.journal.Renew(ctx, id, owner)
					cancel()
				}
			case <-stopped.Done():
				{
					return
				}
			}
		}
	}()
}

// release ends the lease.
func (s *saga) release(ctx context.Context) {
	if s.stop != nil {
		s.stop()
		s.stop = nil
	}
	_ = s.journal.Release(ctx, s.id, s.owner)
}

// change runs a change of the record. If its revision is not the expected one, the
// answer to an earlier change can be lost, or another pod has taken over.
func (s *saga) change(ctx context.Context, fn func() (uint64, error)) error {
	revision, err := fn()
	if errors.Is(err, store.ErrConflict) {
		var data []byte
		var latest uint64
		data, latest, err = s.journal.Get(ctx, s.id)
		if err != nil {
			return err
		}
		if ownerOf(data) != s.owner {
			s.lost = true
			return store.ErrConflict
		}
		s.revision = latest
		revision, err = fn()
	}
	if err != nil {
		return err
	}
	s.revision = revision
	return nil
}

// Commit is called after a success, before the client gets the response. It removes
// the record. After an error, everything has to be rolled back.
func (s *State) Commit(ctx context.Context) error {
	s.mut.Lock()
	current := s.saga
	s.mut.Unlock()
	if current == nil {
		return nil
	}
	current.mut.Lock()
	defer current.mut.Unlock()
	if current.revision != 0 {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
		defer cancel()
		if current.lost {
			return fmt.Errorf("store: %w", store.ErrConflict)
		}
		err := current.change(ctx, func() (uint64, error) {
			return 0, current.journal.Remove(ctx, current.id, current.revision)
		})
		if err != nil {
			return fmt.Errorf("store: %w", err)
		}
		current.release(ctx)
	}
	s.mut.Lock()
	defer s.mut.Unlock()
	s.saga = nil
	return nil
}

// RollBack undoes everything that was done until now, beginning with the latest step.
// Every step is undone, even if another one cannot be. It does not wait for that,
// because the client could be gone.
func (s *State) RollBack(ctx context.Context) {
	s.mut.Lock()
	current := s.saga
	s.saga = nil
	s.mut.Unlock()
	if current == nil || len(current.steps) == 0 && current.revision == 0 {
		return
	}
	detached, _ := s.Detach(false)
	ctx = context.WithoutCancel(ctx)
	run := func(limit context.Context) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(limit, cancel)()
		detached.undo(ctx, current)
	}
	// A rollback must not be left out, so it runs here if nothing else can run it.
	if s.Background == nil || !s.Background.Run(run) {
		run(context.Background())
	}
}

// undo runs the rollbacks of a saga. The state must not be used for anything else.
func (s *State) undo(ctx context.Context, current *saga) {
	current.mut.Lock()
	defer current.mut.Unlock()
	if current.revision != 0 {
		// The record is brought up to date, and shows whether another pod has taken over.
		_ = s.save(ctx, current)
		if current.lost {
			// The other pod knows all steps that were saved.
			current.steps = slices.DeleteFunc(current.steps, func(item *step) bool { return item.saved })
			current.revision = 0
		}
	}

	var last error
	for i := len(current.steps) - 1; i >= 0; i-- {
		item := current.steps[i]
		err := s.run(ctx, item)
		if err == nil {
			current.steps = slices.Delete(current.steps, i, i+1)
			if current.revision != 0 && len(current.steps) != 0 {
				_ = s.save(ctx, current)
			}
			s.done(item.id, ROLLBACK_SUCCESS, nil)
			continue
		}
		last = err
		result := ROLLBACK_FAILURE
		if current.revision != 0 && time.Since(current.created) < s.Policy.MaxAge {
			result = ROLLBACK_RETRY
		}
		s.done(item.id, result, err)
	}
	if current.revision != 0 {
		s.finish(ctx, current, last)
	}
}

// finish removes the record, or keeps it for another round.
func (s *State) finish(ctx context.Context, current *saga, last error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	defer current.release(ctx)
	switch {
	case last == nil:
		{
			// If this fails, everything is undone again later, which services must accept.
			_ = current.change(ctx, func() (uint64, error) {
				return 0, current.journal.Remove(ctx, current.id, current.revision)
			})
		}
	case time.Since(current.created) < s.Policy.MaxAge:
		{
			current.rounds++
			_ = s.save(ctx, current)
		}
	default:
		{
			data, err := s.encode(current)
			if err == nil {
				_ = current.change(ctx, func() (uint64, error) {
					return 0, current.journal.Bury(ctx, current.id, data, current.revision)
				})
			}
		}
	}
}

// done reports a result.
func (s *State) done(id string, result RollbackResult, err error) {
	if s.Policy.Observer != nil {
		s.Policy.Observer.RolledBack(id, result, err)
	}
}

// run tries a rollback until it succeeds.
func (s *State) run(ctx context.Context, item *step) error {
	ctx = WithState(ctx, s)
	pause := s.Policy.Interval
	for attempt := 1; ; attempt++ {
		err := item.try(ctx)
		if err == nil {
			return nil
		}
		if attempt >= s.Policy.Attempts {
			return fmt.Errorf("failed after %d attempts: %w", attempt, err)
		}
		timer := time.NewTimer(pause)
		select {
		case <-timer.C:
		case <-ctx.Done():
			{
				timer.Stop()
				return fmt.Errorf("stopped after %d attempts: %w", attempt, err)
			}
		}
		pause = min(2*pause, maxRollbackInterval)
	}
}

// try runs the flow once.
func (s *step) try(ctx context.Context) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	root := DefaultResponseNode(s.response.Clone())
	defer CloseAll(root)
	return s.rollback.Flow.Do(ctx, root, s.request.Clone(ctx))
}

// Recover undoes a request of a pod that has ended, or tries again what has failed
// before. The state must be new. find returns the rollback with a key, or nil. It
// returns false if there is nothing to do now.
func (s *State) Recover(ctx context.Context, id string, find func(key string) *Rollback) (bool, error) {
	current := &saga{journal: s.Journal, lease: s.Policy.Lease, id: id, owner: rand.Text()}
	access, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	ok, err := s.Journal.Acquire(access, id, current.owner)
	if err != nil || !ok {
		return false, err
	}
	current.renew()
	ready := false
	defer func() {
		if !ready {
			current.release(context.WithoutCancel(ctx))
		}
	}()

	data, revision, err := s.Journal.Get(access, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	next, err := s.decode(current, data, find)
	if err != nil {
		if _, _, created := RouteOf(data); time.Since(created) > s.Policy.MaxAge {
			_ = s.Journal.Bury(access, id, data, revision)
		}
		return false, err
	}
	if time.Now().Before(next) {
		return false, nil
	}
	// With the new owner in the record, the old pod notices that it was replaced.
	current.revision = revision
	if data, err = s.encode(current); err != nil {
		return false, err
	}
	if current.revision, err = s.Journal.Update(access, id, data, revision); err != nil {
		if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	ready = true
	s.undo(ctx, current)
	return true, nil
}

// IsSuccess returns whether a flow has done its work: nothing failed, and the latest
// response is not an error.
func IsSuccess(root ResponseNode, err error) bool {
	return err == nil && Answer(Last(root)).StatusCode < http.StatusBadRequest
}
