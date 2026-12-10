// Copyright 2017 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package libkbfs

import (
	"context"
	"sync"
	"time"

	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/logger"
)

const (
	fetchDeciderBackgroundTimeout = 10 * time.Second
)

// fetchDecider is a struct that helps avoid having too frequent calls
// into a remote server.
type fetchDecider struct {
	clockGetter

	log     logger.Logger
	vlog    *libkb.VDebugLog
	fetcher func(ctx context.Context) error
	tagKey  any
	tagName string

	blockingForTest chan<- struct{}

	lock    sync.Mutex
	readyCh chan struct{}
	errPtr  *error

	// bgCtx is canceled by Shutdown, which makes new background
	// fetches refuse to start. bgWG tracks the running ones.
	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup
}

func newFetchDecider(
	log logger.Logger, vlog *libkb.VDebugLog,
	fetcher func(ctx context.Context) error, tagKey any, tagName string,
	clock clockGetter,
) *fetchDecider {
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &fetchDecider{
		log:         log,
		vlog:        vlog,
		fetcher:     fetcher,
		tagKey:      tagKey,
		tagName:     tagName,
		clockGetter: clock,
		bgCtx:       bgCtx,
		bgCancel:    bgCancel,
	}
}

// Shutdown cancels any background fetch and waits for the running
// ones to exit, or for ctx to be done.
func (fd *fetchDecider) Shutdown(ctx context.Context) error {
	fd.lock.Lock()
	fd.bgCancel()
	fd.lock.Unlock()
	return waitWithCtx(ctx, &fd.bgWG)
}

func (fd *fetchDecider) launchBackgroundFetch(ctx context.Context) (
	readyCh <-chan struct{}, errPtr *error,
) {
	fd.lock.Lock()
	defer fd.lock.Unlock()

	if fd.readyCh != nil {
		fd.vlog.CLogf(ctx, libkb.VLog1, "Waiting on existing fetch")
		// There's already a fetch in progress.
		return fd.readyCh, fd.errPtr
	}

	if err := fd.bgCtx.Err(); err != nil {
		// Shut down: don't start a new fetch.
		done := make(chan struct{})
		close(done)
		return done, &err
	}

	fd.readyCh = make(chan struct{})
	fd.errPtr = new(error)

	id, err := MakeRandomRequestID()
	if err != nil {
		fd.log.Warning("Couldn't generate a random request ID: %v", err)
	}
	fd.vlog.CLogf(
		ctx, libkb.VLog1, "Spawning fetch in background with tag:%s=%v",
		fd.tagName, id)
	fd.bgWG.Go(func() {
		// Derive from bgCtx, not the caller's ctx, so the fetch
		// doesn't get canceled when returned, but still stops on
		// Shutdown.
		logTags := make(logger.CtxLogTags)
		logTags[fd.tagKey] = fd.tagName
		bgCtx := logger.NewContextWithLogTags(fd.bgCtx, logTags)
		bgCtx = context.WithValue(bgCtx, fd.tagKey, id)
		// Make sure a timeout is on the context, in case the
		// RPC blocks forever somehow, where we'd end up with
		// never resetting backgroundInProcess flag again.
		bgCtx, cancel := context.WithTimeout(
			bgCtx, fetchDeciderBackgroundTimeout)
		defer cancel()
		err := fd.fetcher(bgCtx)

		// Notify everyone we're done fetching.
		fd.lock.Lock()
		defer fd.lock.Unlock()
		fd.vlog.CLogf(bgCtx, libkb.VLog1, "Finished fetch: %+v", err)
		*fd.errPtr = err
		close(fd.readyCh)
		fd.readyCh = nil
		fd.errPtr = nil
	})
	return fd.readyCh, fd.errPtr
}

// waitWithCtx waits for wg to finish, or for ctx to be done.
func waitWithCtx(ctx context.Context, wg *sync.WaitGroup) error {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Do decides whether to block on a fetch, launch a background fetch
// and use existing cached value, or simply use the existing cached
// value with no more fetching. The caller can provide a positive
// tolerance, to accept stale LimitBytes and UsageBytes data. If
// tolerance is 0 or negative, this always makes a blocking call using
// `fd.fetcher`.
//
// 1) If the age of cached data is more than blockTolerance, it blocks
// until a new value is fetched and ready in the caller's cache.
// 2) Otherwise, if the age of cached data is more than bgTolerance,
// a background RPC is spawned to refresh cached data using `fd.fetcher`,
// but returns immediately to let the caller use stale data.
// 3) Otherwise, it returns immediately
func (fd *fetchDecider) Do(
	ctx context.Context, bgTolerance, blockTolerance time.Duration,
	cachedTimestamp time.Time,
) (err error) {
	past := fd.Clock().Now().Sub(cachedTimestamp)
	switch {
	case past > blockTolerance || cachedTimestamp.IsZero():
		fd.vlog.CLogf(
			ctx, libkb.VLog1, "Blocking on fetch; cached data is %s old", past)
		readyCh, errPtr := fd.launchBackgroundFetch(ctx)

		if fd.blockingForTest != nil {
			fd.blockingForTest <- struct{}{}
		}

		select {
		case <-readyCh:
			return *errPtr
		case <-ctx.Done():
			return ctx.Err()
		}
	case past > bgTolerance:
		fd.vlog.CLogf(ctx, libkb.VLog1, "Cached data is %s old", past)
		_, _ = fd.launchBackgroundFetch(ctx)
		// Return immediately, with no error, since the caller can
		// just use the existing cache value.
		return nil
	default:
		fd.vlog.CLogf(ctx, libkb.VLog1, "Using cached data from %s ago", past)
		return nil
	}
}
