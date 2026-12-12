/*
Copyright 2019 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package nodetasks

import (
	"errors"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"k8s.io/kops/upup/pkg/fi"
)

func TestServiceTask_Deps(t *testing.T) {
	s := &Service{}

	tasks := make(map[string]fi.NodeupTask)
	tasks["LoadImageTask1"] = &LoadImageTask{}
	tasks["FileTask1"] = &File{}

	deps := s.GetDependencies(tasks)
	expected := []fi.NodeupTask{tasks["FileTask1"]}
	if !reflect.DeepEqual(expected, deps) {
		t.Fatalf("unexpected deps.  expected=%v, actual=%v", expected, deps)
	}
}

type FakeTask struct{}

func (t *FakeTask) Run(*fi.NodeupContext) error {
	panic("not implemented")
}

func TestServiceTask_UnknownTypes(t *testing.T) {
	s := &Service{}

	tasks := make(map[string]fi.NodeupTask)
	tasks["FakeTask1"] = &FakeTask{}

	deps := s.GetDependencies(tasks)
	expected := []fi.NodeupTask{tasks["FakeTask1"]}
	if !reflect.DeepEqual(expected, deps) {
		t.Fatalf("unexpected deps.  expected=%v, actual=%v", expected, deps)
	}
}

func TestSystemdReloader_CoalescesConcurrentWrites(t *testing.T) {
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	r := newSystemdReloader(func() error {
		n := calls.Add(1)
		if n == 1 {
			started <- struct{}{}
			<-release
		}
		return nil
	})

	seq1 := r.markDirty()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := r.reloadIfNeeded(seq1); err != nil {
			t.Errorf("reload 1 failed: %v", err)
		}
	}()
	<-started

	for i := 0; i < 4; i++ {
		seq := r.markDirty()
		wg.Add(1)
		go func(s uint64) {
			defer wg.Done()
			if err := r.reloadIfNeeded(s); err != nil {
				t.Errorf("reload failed: %v", err)
			}
		}(seq)
	}

	close(release)
	wg.Wait()

	if got := calls.Load(); got != 2 {
		t.Fatalf("reload calls = %d, want 2", got)
	}
}

func TestSystemdReloader_AlreadyCovered(t *testing.T) {
	var calls atomic.Int32
	r := newSystemdReloader(func() error {
		calls.Add(1)
		return nil
	})

	seq1 := r.markDirty()
	seq2 := r.markDirty()
	if err := r.reloadIfNeeded(seq1); err != nil {
		t.Fatalf("reload 1 failed: %v", err)
	}
	if err := r.reloadIfNeeded(seq2); err != nil {
		t.Fatalf("reload 2 failed: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("reload calls = %d, want 1", got)
	}
}

func TestSystemdReloader_PropagatesError(t *testing.T) {
	wantErr := errors.New("reload failed")
	r := newSystemdReloader(func() error {
		return wantErr
	})

	seq := r.markDirty()
	if err := r.reloadIfNeeded(seq); !errors.Is(err, wantErr) {
		t.Fatalf("reload error = %v, want %v", err, wantErr)
	}
}

func TestSystemdReloader_FailedReloadWakesWaiter(t *testing.T) {
	wantErr := errors.New("reload failed")
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	r := newSystemdReloader(func() error {
		if calls.Add(1) == 1 {
			started <- struct{}{}
			<-release
			return wantErr
		}
		return nil
	})

	seq1 := r.markDirty()
	err1Ch := make(chan error, 1)
	go func() {
		err1Ch <- r.reloadIfNeeded(seq1)
	}()
	<-started

	seq2 := r.markDirty()
	err2Ch := make(chan error, 1)
	go func() {
		err2Ch <- r.reloadIfNeeded(seq2)
	}()

	for {
		r.mu.Lock()
		waiting := r.waiters
		r.mu.Unlock()
		if waiting == 1 {
			break
		}
		runtime.Gosched()
	}
	close(release)

	if err := <-err1Ch; !errors.Is(err, wantErr) {
		t.Fatalf("first reload error = %v, want %v", err, wantErr)
	}
	if err := <-err2Ch; err != nil {
		t.Fatalf("waiter retry error = %v, want nil", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("reload calls = %d, want 2", got)
	}
}

func TestParseUnitFileStateEnabled(t *testing.T) {
	tests := []struct {
		state string
		want  bool
	}{
		{state: "enabled", want: true},
		{state: "enabled-runtime", want: true},
		{state: "disabled", want: false},
		{state: "static", want: false},
		{state: "indirect", want: false},
		{state: "masked", want: false},
		{state: "masked-runtime", want: false},
		{state: "", want: false},
		{state: "unexpected-state", want: false},
	}

	for _, tc := range tests {
		if got := parseUnitFileStateEnabled(tc.state); got != tc.want {
			t.Errorf("parseUnitFileStateEnabled(%q) = %v, want %v", tc.state, got, tc.want)
		}
	}
}
