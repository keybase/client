package utils

import (
	"slices"

	"golang.org/x/sync/errgroup"
)

// StoppedGroups holds errgroups that were told to stop until they have
// exited, so that a Wait covers every one of them. Groups that have exited
// are dropped on the next Add or Wait. Callers serialize its use.
type StoppedGroups struct {
	done []chan struct{}
}

// Add holds eg until it exits. Nothing may start more work in eg after this.
func (s *StoppedGroups) Add(eg *errgroup.Group) {
	s.prune()
	ch := make(chan struct{})
	go func() {
		_ = eg.Wait()
		close(ch)
	}()
	s.done = append(s.done, ch)
}

// Wait returns a channel that is closed once every group added so far has
// exited.
func (s *StoppedGroups) Wait() chan struct{} {
	s.prune()
	pending := slices.Clone(s.done)
	ch := make(chan struct{})
	go func() {
		for _, d := range pending {
			<-d
		}
		close(ch)
	}()
	return ch
}

// Pending returns how many groups added so far have not yet exited.
func (s *StoppedGroups) Pending() int {
	s.prune()
	return len(s.done)
}

func (s *StoppedGroups) prune() {
	s.done = slices.DeleteFunc(s.done, func(ch chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	})
}
