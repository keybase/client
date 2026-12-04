package utils

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

func (s *StoppedGroups) pending() int {
	s.prune()
	return len(s.done)
}

// Groups that have exited are let go, not kept until the next Wait.
func TestStoppedGroupsPrunesExitedGroups(t *testing.T) {
	var s StoppedGroups
	release := make(chan struct{})
	var running errgroup.Group
	running.Go(func() error {
		<-release
		return nil
	})
	s.Add(&running)
	for range 10 {
		var eg errgroup.Group
		eg.Go(func() error { return nil })
		s.Add(&eg)
	}
	require.Eventually(t, func() bool { return s.pending() == 1 }, 5*time.Second, time.Millisecond,
		"exited groups were kept")

	wait := s.Wait()
	select {
	case <-wait:
		require.FailNow(t, "Wait did not wait for the running group")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-wait:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Wait never finished")
	}
	require.Eventually(t, func() bool { return s.pending() == 0 }, 5*time.Second, time.Millisecond)
}

func TestStoppedGroupsWaitWithNothingPending(t *testing.T) {
	var s StoppedGroups
	select {
	case <-s.Wait():
	default:
		require.FailNow(t, "Wait with nothing pending did not return a closed channel")
	}
}
