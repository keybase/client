package storage

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/chat/utils"
	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/kyokomi/emoji/v2"
)

func init() {
	// Don't add padding between emojis, we want skin tones to be rendered
	// correctly.
	emoji.ReplacePadding = ""
}

const (
	reacjiDiskVersion = 3
	// reacjiMaxHistory caps the saved history; the UI shows 5.
	reacjiMaxHistory = 100
)

// If the user has less than 5 favorite reacjis we stuff these defaults in.
var DefaultTopReacjis = []keybase1.UserReacji{
	{Name: ":+1:"},
	{Name: ":-1:"},
	{Name: ":joy:"},
	{Name: ":sunglasses:"},
	{Name: ":tada:"},
}

func EmojiAliasList(shortCode string) []string {
	return emojiRevCodeMap[emojiCodeMap[shortCode]]
}

// EmojiHasAlias flags if the given `shortCode` has multiple aliases with other
// codes.
func EmojiHasAlias(shortCode string) bool {
	return len(EmojiAliasList(shortCode)) > 1
}

// EmojiExists flags if the given `shortCode` is a valid emoji
func EmojiExists(shortCode string) bool {
	return len(EmojiAliasList(shortCode)) > 0
}

// NormalizeShortCode normalizes a given `shortCode` to a deterministic alias.
func NormalizeShortCode(shortCode string) string {
	shortLists := EmojiAliasList(shortCode)
	if len(shortLists) == 0 {
		return shortCode
	}
	return shortLists[0]
}

type ReacjiInternalStorage struct {
	FrequencyMap map[string]int
	MtimeMap     map[string]gregor1.Time
	SkinTone     keybase1.ReacjiSkinTone
}

func NewReacjiInternalStorage() ReacjiInternalStorage {
	return ReacjiInternalStorage{
		FrequencyMap: make(map[string]int),
		MtimeMap:     make(map[string]gregor1.Time),
	}
}

func (r ReacjiInternalStorage) deepCopy() ReacjiInternalStorage {
	res := NewReacjiInternalStorage()
	maps.Copy(res.FrequencyMap, r.FrequencyMap)
	maps.Copy(res.MtimeMap, r.MtimeMap)
	res.SkinTone = r.SkinTone
	return res
}

var reacjiMemCache = &userMemCache[ReacjiInternalStorage]{}

// reacjiStoreLock serializes every ReacjiStore's read-modify-write of the
// shared reacjiMemCache and disk entry. Callers make a new ReacjiStore per
// call, so a per-store lock would not cover them.
var reacjiStoreLock sync.Mutex

type reacjiPair struct {
	name  string
	score float64
	freq  int
}

func newReacjiPair(name string, freq int, score float64) reacjiPair {
	return reacjiPair{
		name:  name,
		freq:  freq,
		score: score,
	}
}

// rankReacjis orders reacjis by score (frequency and mtime) and then
// alphabetically.
func rankReacjis(freqs map[string]int, mtimes map[string]gregor1.Time) []reacjiPair {
	pairs := make([]reacjiPair, 0, len(freqs))
	for name, freq := range freqs {
		score := ScoreByFrequencyAndMtime(freq, mtimes[name])
		pairs = append(pairs, newReacjiPair(name, freq, score))
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].score == pairs[j].score {
			return pairs[i].name < pairs[j].name
		}
		return pairs[i].score > pairs[j].score
	})
	return pairs
}

type reacjiDiskEntry struct {
	Version int
	// reacji name -> frequency
	Data ReacjiInternalStorage
}

type ReacjiStore struct {
	globals.Contextified
	utils.DebugLabeler

	keyFn userKeyFn
}

// Keeps map counting emoji used in reactions for each user. Used to populate
// the reacji heads up display.
// Data is stored in an encrypted leveldb in the form:
//
//	uid -> {
//	               reacjiName: frequency,
//	               ":+1:": 5,
//	               ...
//	        },
func NewReacjiStore(g *globals.Context) *ReacjiStore {
	return &ReacjiStore{
		Contextified: globals.NewContextified(g),
		DebugLabeler: utils.NewDebugLabeler(g.ExternalG(), "ReacjiStore", false),
		keyFn:        newUserKeyFn(g.ExternalG()),
	}
}

func (s *ReacjiStore) encryptedDB(uid gregor1.UID) *encrypteddb.EncryptedDB {
	return newUserEncryptedDB(s.G().ExternalG(), uid, s.keyFn)
}

func (s *ReacjiStore) dbKey(uid gregor1.UID) libkb.DbKey {
	return libkb.DbKey{
		Typ: libkb.DBChatReacji,
		Key: fmt.Sprintf("ri:%s", uid),
	}
}

// populateCacheLocked returns a private copy of uid's data and the memory
// cache generation it was read at. An entry that can never be read (corrupt,
// or boxed with a key this device no longer has) is deleted and treated as
// missing. Any other read error is returned and nothing is cached, so a later
// put cannot write a near-empty map over the history.
func (s *ReacjiStore) populateCacheLocked(ctx context.Context, uid gregor1.UID) (ReacjiInternalStorage, uint64, error) {
	found, cache, gen := reacjiMemCache.Get(uid)
	if found {
		return cache, gen, nil
	}

	dbKey := s.dbKey(uid)
	var entry reacjiDiskEntry
	found, err := s.encryptedDB(uid).GetOrDropUnusable(ctx, dbKey, &entry)
	switch {
	case err != nil:
		s.Debug(ctx, "unable to read reacji map: %v", err)
		return cache, gen, err
	case !found:
		s.Debug(ctx, "reacji map not found on disk")
	case entry.Version != reacjiDiskVersion:
		// drop the history if our format changed
		s.Debug(ctx, "Deleting reacjiCache found version %d, current version %d", entry.Version, reacjiDiskVersion)
		if err = s.encryptedDB(uid).Delete(ctx, dbKey); err != nil {
			s.Debug(ctx, "unable to delete cache entry: %v", err)
		}
	default:
		cache = entry.Data.deepCopy()
		// Normalized duplicated aliases
		for name, freq := range entry.Data.FrequencyMap {
			normalized := NormalizeShortCode(name)
			if name != normalized {
				cache.FrequencyMap[normalized] += freq
				if cache.MtimeMap[name] > cache.MtimeMap[normalized] {
					cache.MtimeMap[normalized] = cache.MtimeMap[name]
				}
				delete(cache.FrequencyMap, name)
				delete(cache.MtimeMap, name)
			}
		}
	}
	reacjiMemCache.Put(uid, cache, gen)
	return cache, gen, nil
}

func (s *ReacjiStore) PutReacji(ctx context.Context, uid gregor1.UID, shortCode string) error {
	reacjiStoreLock.Lock()
	defer reacjiStoreLock.Unlock()
	if !EmojiHasAlias(shortCode) && !globals.EmojiPattern.MatchString(shortCode) {
		return nil
	}
	cache, gen, err := s.populateCacheLocked(ctx, uid)
	if err != nil {
		return err
	}
	shortCode = NormalizeShortCode(shortCode)
	cache.FrequencyMap[shortCode]++
	cache.MtimeMap[shortCode] = gregor1.ToTime(time.Now())
	if len(cache.FrequencyMap) > reacjiMaxHistory {
		// rank all but the new reacji, which scores below anything used twice
		rest := maps.Clone(cache.FrequencyMap)
		delete(rest, shortCode)
		for _, p := range rankReacjis(rest, cache.MtimeMap)[reacjiMaxHistory-1:] {
			delete(cache.FrequencyMap, p.name)
			delete(cache.MtimeMap, p.name)
		}
	}
	return s.putLocked(ctx, uid, cache, gen)
}

// putLocked writes cache to disk and then to the memory cache; see
// userMemCache.write.
func (s *ReacjiStore) putLocked(ctx context.Context, uid gregor1.UID, cache ReacjiInternalStorage, gen uint64) error {
	return reacjiMemCache.write(ctx, s.encryptedDB(uid), s.dbKey(uid), uid, cache, reacjiDiskEntry{
		Version: reacjiDiskVersion,
		Data:    cache,
	}, gen)
}

func (s *ReacjiStore) PutSkinTone(ctx context.Context, uid gregor1.UID,
	skinTone keybase1.ReacjiSkinTone,
) error {
	reacjiStoreLock.Lock()
	defer reacjiStoreLock.Unlock()

	if skinTone > 5 {
		skinTone = 0
	}

	cache, gen, err := s.populateCacheLocked(ctx, uid)
	if err != nil {
		return err
	}
	cache.SkinTone = skinTone
	return s.putLocked(ctx, uid, cache, gen)
}

// GetInternalStore returns a copy of uid's data, or empty data if it cannot be
// read.
func (s *ReacjiStore) GetInternalStore(ctx context.Context, uid gregor1.UID) ReacjiInternalStorage {
	reacjiStoreLock.Lock()
	defer reacjiStoreLock.Unlock()
	cache, _, err := s.populateCacheLocked(ctx, uid)
	if err != nil {
		return NewReacjiInternalStorage()
	}
	return cache
}

// UserReacjis returns the user's most frequently used reacjis falling back to
// `DefaultTopReacjis` if there is not enough history. Results are ordered by
// frequency and then alphabetically.
func (s *ReacjiStore) UserReacjis(ctx context.Context, uid gregor1.UID) keybase1.UserReacjis {
	noAnim, err := s.G().EmojiSource.AnimationsDisabled(ctx)
	if err != nil {
		s.Debug(ctx, "UserReacjis: failed to read animation setting: %s", err)
		noAnim = false
	}

	// Everything below works on a private copy and saves nothing, so a failed
	// harvest only leaves an emoji out of this result.
	reacjiStoreLock.Lock()
	cache, _, err := s.populateCacheLocked(ctx, uid)
	reacjiStoreLock.Unlock()
	if err != nil {
		cache = NewReacjiInternalStorage()
	}

	customMap := make(map[string]string)
	customMapNoAnim := make(map[string]string)
	// resolve custom emoji
	for name := range cache.FrequencyMap {
		if s.G().EmojiSource.IsStockEmoji(name) {
			continue
		}
		harvested, err := s.G().EmojiSource.Harvest(ctx, name, uid, chat1.ConversationID{},
			types.EmojiHarvestModeFast)
		if err != nil {
			s.Debug(ctx, "UserReacjis: failed to harvest possible custom: %s", err)
			delete(cache.FrequencyMap, name)
			continue
		}
		if len(harvested) == 0 {
			s.Debug(ctx, "UserReacjis: no harvest results for possible custom")
			delete(cache.FrequencyMap, name)
			continue
		}
		source, noAnimSource, err := s.G().EmojiSource.RemoteToLocalSource(ctx, harvested[0].Source, noAnim)
		if err != nil {
			s.Debug(ctx, "UserReacjis: failed to convert to local source: %s", err)
			delete(cache.FrequencyMap, name)
			continue
		}
		if !source.IsHTTPSrv() || !noAnimSource.IsHTTPSrv() {
			s.Debug(ctx, "UserReacjis: not http srv source")
			delete(cache.FrequencyMap, name)
			continue
		}
		customMap[name] = source.Httpsrv()
		customMapNoAnim[name] = noAnimSource.Httpsrv()
	}

	// add defaults if needed so we always return some values
	for _, el := range DefaultTopReacjis {
		if len(cache.FrequencyMap) >= len(DefaultTopReacjis) {
			break
		}
		if _, ok := cache.FrequencyMap[el.Name]; !ok {
			cache.FrequencyMap[el.Name] = 0
			cache.MtimeMap[el.Name] = 0
		}
	}

	pairs := rankReacjis(cache.FrequencyMap, cache.MtimeMap)
	reacjis := make([]keybase1.UserReacji, 0, len(pairs))
	for _, p := range pairs {
		if len(reacjis) >= len(DefaultTopReacjis) && p.freq == 0 {
			continue
		}
		reacji := keybase1.UserReacji{
			Name: p.name,
		}
		if addr, ok := customMap[p.name]; ok {
			reacji.CustomAddr = &addr
		}
		if addr, ok := customMapNoAnim[p.name]; ok {
			reacji.CustomAddrNoAnim = &addr
		}
		reacjis = append(reacjis, reacji)
	}

	return keybase1.UserReacjis{
		TopReacjis: reacjis,
		SkinTone:   cache.SkinTone,
	}
}
