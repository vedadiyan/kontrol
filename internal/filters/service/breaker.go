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

package service

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// Breaker stops calls to a service after several failures in a row. After a while,
	// it allows a single call. If that is successful, all calls are allowed again.
	Breaker struct {
		failures int
		pause    time.Duration
		now      func() time.Time

		mut     sync.Mutex
		failed  int
		until   time.Time
		probing bool
	}
)

// NewBreaker returns a breaker that stops calls for the given time after the given
// number of failures.
func NewBreaker(failures int, pause time.Duration) *Breaker {
	return &Breaker{failures: failures, pause: pause, now: time.Now}
}

// Allow returns an error if the service must not be called now. Otherwise, Report or
// Forget must be called later.
func (b *Breaker) Allow() error {
	b.mut.Lock()
	defer b.mut.Unlock()
	if b.failed < b.failures {
		return nil
	}
	left := b.until.Sub(b.now())
	if left <= 0 && !b.probing {
		b.probing = true
		return nil
	}
	out := pipeline.NewStatusError(http.StatusServiceUnavailable, "service is not called after %d failures", b.failed)
	out.Header = http.Header{"Retry-After": {strconv.Itoa(max(1, int(left.Seconds()+0.999)))}}
	return out
}

// Report stores the result of a call.
func (b *Breaker) Report(success bool) {
	b.mut.Lock()
	defer b.mut.Unlock()
	b.probing = false
	if success {
		b.failed = 0
		return
	}
	b.failed++
	if b.failed >= b.failures {
		b.until = b.now().Add(b.pause)
	}
}

// Forget is called if a call says nothing about the service.
func (b *Breaker) Forget() {
	b.mut.Lock()
	defer b.mut.Unlock()
	b.probing = false
}
