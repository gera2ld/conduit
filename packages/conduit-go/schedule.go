package conduitgo

import (
	"fmt"
	"slices"
	"strings"
	"sync"
)

// schedule decides when each step may go ahead. Every step runs at once, and waits for
// the steps it turns out to read.
type schedule struct {
	steps map[string]*stepState

	mu       sync.Mutex
	waitsFor map[string][]string
	err      error
}

// stepState is one step's outcome. res and err are set before done is closed, and only
// read after.
type stepState struct {
	done chan struct{}
	res  *stepResult
	err  error
}

func newSchedule(steps []Step) *schedule {
	s := &schedule{steps: map[string]*stepState{}, waitsFor: map[string][]string{}}
	for _, step := range steps {
		s.steps[step.ID] = &stepState{done: make(chan struct{})}
	}
	return s
}

// finish records a step's outcome and releases the steps waiting for it.
func (s *schedule) finish(id string, res *stepResult, err error) {
	if err != nil {
		s.mu.Lock()
		if s.err == nil {
			s.err = err
		}
		s.mu.Unlock()
	}
	state := s.steps[id]
	state.res, state.err = res, err
	close(state.done)
}

// failure returns the first error of any step.
func (s *schedule) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// wait blocks until step id has finished, on behalf of step waiter. It fails if the
// step does not exist, or if it is itself waiting, directly or not, for waiter.
// The output waits as "", after every step has finished.
func (s *schedule) wait(waiter, id string) (*stepResult, error) {
	state, ok := s.steps[id]
	if !ok {
		return nil, fmt.Errorf("unknown step %q", id)
	}
	select {
	case <-state.done:
	default:
		// Checked and recorded under one lock, or two steps could start waiting for
		// each other at the same moment and both miss it.
		s.mu.Lock()
		if path := s.findPath(id, waiter, map[string]bool{}); path != nil {
			s.mu.Unlock()
			return nil, fmt.Errorf("Cycle detected in conduit steps: %s",
				strings.Join(append([]string{waiter}, path...), " -> "))
		}
		s.waitsFor[waiter] = append(s.waitsFor[waiter], id)
		s.mu.Unlock()
		<-state.done
	}
	return state.res, state.err
}

// findPath returns the chain of waits from one step to another, if there is one.
func (s *schedule) findPath(from, to string, seen map[string]bool) []string {
	if from == to {
		return []string{to}
	}
	if seen[from] {
		return nil
	}
	seen[from] = true
	for _, next := range s.waitsFor[from] {
		if path := s.findPath(next, to, seen); path != nil {
			return slices.Insert(path, 0, from)
		}
	}
	return nil
}
