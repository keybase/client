package storage

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/chat/utils"
	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
)

const (
	giphyDiskVersion = 2
	// giphyMaxResults caps the saved history; the UI shows at most 7.
	giphyMaxResults = 100
)

// track frequency/mtime of giphy search results that are sent.
type GiphyResultFrequency struct {
	Result chat1.GiphySearchResult
	Count  int
	Mtime  gregor1.Time
}

// Locally track the usage of particular giphy images to power the UI.
type GiphyInternalStorage struct {
	// targetURL -> result frequency/mtime
	Results map[string]GiphyResultFrequency
}

func NewGiphyInternalStorage() GiphyInternalStorage {
	return GiphyInternalStorage{
		Results: make(map[string]GiphyResultFrequency),
	}
}

//nolint:unused // userMemCache calls it through its type constraint, which the linter misses
func (g GiphyInternalStorage) deepCopy() GiphyInternalStorage {
	res := NewGiphyInternalStorage()
	maps.Copy(res.Results, g.Results)
	return res
}

var giphyMemCache = &userMemCache[GiphyInternalStorage]{version: giphyDiskVersion}

// giphyStoreLock serializes every GiphyStore's read-modify-write of the shared
// giphyMemCache and disk entry. Callers make a new GiphyStore per call, so a
// per-store lock would not cover them.
var giphyStoreLock sync.Mutex

type GiphyStore struct {
	globals.Contextified
	utils.DebugLabeler

	keyFn userKeyFn
}

// Keeps map counting giphy send, partitioned by user. Used to populate
// the giphy default display/command HUD.
// Data is stored in an encrypted leveldb in the form:
//
//		uid -> {
//		         {
//	               targetUrl: {GiphyResult, frequency, mtime},
//	               ...
//	             },
//		},
func NewGiphyStore(g *globals.Context) *GiphyStore {
	return &GiphyStore{
		Contextified: globals.NewContextified(g),
		DebugLabeler: utils.NewDebugLabeler(g.ExternalG(), "GiphyStore", false),
		keyFn:        GetSecretBoxKeyWithUID,
	}
}

func (s *GiphyStore) encryptedDB(uid gregor1.UID) *encrypteddb.EncryptedDB {
	return newUserEncryptedDB(s.G().ExternalG(), uid, s.keyFn)
}

func (s *GiphyStore) dbKey(uid gregor1.UID) libkb.DbKey {
	return libkb.DbKey{
		Typ: libkb.DBChatGiphy,
		Key: fmt.Sprintf("gi:%s", uid),
	}
}

// populateCacheLocked returns a private copy of uid's data and the memory
// cache generation it was read at; see userMemCache.load.
func (s *GiphyStore) populateCacheLocked(ctx context.Context, uid gregor1.UID) (GiphyInternalStorage, uint64, error) {
	cache, gen, err := giphyMemCache.load(ctx, s.encryptedDB(uid), s.dbKey(uid), uid,
		func(data GiphyInternalStorage) GiphyInternalStorage {
			if data.Results == nil {
				data.Results = make(map[string]GiphyResultFrequency)
			}
			return data
		})
	if err != nil {
		s.Debug(ctx, "unable to read giphy map: %v", err)
	}
	return cache, gen, err
}

// putLocked writes cache to disk and then to the memory cache; see
// userMemCache.write.
func (s *GiphyStore) putLocked(ctx context.Context, uid gregor1.UID, cache GiphyInternalStorage, gen uint64) error {
	return giphyMemCache.write(ctx, s.encryptedDB(uid), s.dbKey(uid), uid, cache, gen)
}

func (s *GiphyStore) Put(ctx context.Context, uid gregor1.UID, giphy chat1.GiphySearchResult) error {
	giphyStoreLock.Lock()
	defer giphyStoreLock.Unlock()
	cache, gen, err := s.populateCacheLocked(ctx, uid)
	if err != nil {
		return err
	}
	resultItem, ok := cache.Results[giphy.TargetUrl]
	if !ok {
		resultItem.Result = giphy
	}
	resultItem.Count++
	resultItem.Mtime = gregor1.ToTime(time.Now())
	cache.Results[giphy.TargetUrl] = resultItem
	if len(cache.Results) > giphyMaxResults {
		// rank all but the new pick, which scores below anything used twice
		rest := maps.Clone(cache.Results)
		delete(rest, giphy.TargetUrl)
		for _, p := range rankGiphyResults(rest)[giphyMaxResults-1:] {
			delete(cache.Results, p.result.Result.TargetUrl)
		}
	}

	return s.putLocked(ctx, uid, cache, gen)
}

type giphyFrequencyResultWithScore struct {
	result GiphyResultFrequency
	score  float64
}

// rankGiphyResults orders results by score (frequency and mtime) and then
// alphabetically.
func rankGiphyResults(results map[string]GiphyResultFrequency) []giphyFrequencyResultWithScore {
	pairs := make([]giphyFrequencyResultWithScore, 0, len(results))
	for _, res := range results {
		score := ScoreByFrequencyAndMtime(res.Count, res.Mtime)
		pairs = append(pairs, giphyFrequencyResultWithScore{result: res, score: score})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].score == pairs[j].score {
			return pairs[i].result.Result.TargetUrl < pairs[j].result.Result.TargetUrl
		}
		return pairs[i].score > pairs[j].score
	})
	return pairs
}

// GiphyResults returns the user's most frequently used giphy results.
// Results are ordered by frequency and then alphabetically but may be empty
func (s *GiphyStore) GiphyResults(ctx context.Context, uid gregor1.UID, limit int) []chat1.GiphySearchResult {
	giphyStoreLock.Lock()
	cache, _, err := s.populateCacheLocked(ctx, uid)
	giphyStoreLock.Unlock()
	if err != nil {
		return nil
	}

	pairs := rankGiphyResults(cache.Results)
	if len(pairs) > limit {
		pairs = pairs[:limit]
	}
	results := make([]chat1.GiphySearchResult, 0, len(pairs))
	for _, p := range pairs {
		results = append(results, p.result.Result)
	}
	return results
}
