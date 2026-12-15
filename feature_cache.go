package growthbook

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"
)

// FeatureCacheEntry is a snapshot of feature data persisted by a FeatureCache.
//
// Payload holds the raw GrowthBook feature API response JSON rather than parsed
// structures. This keeps the entry trivially serializable for external backends
// (e.g. Redis) and lets it round-trip without loss: parsed conditions do not
// marshal back to JSON, so storing them would silently drop targeting rules.
// Storing the raw payload also avoids aliasing the client's live feature map.
type FeatureCacheEntry struct {
	// Payload is feature API response JSON (may contain encrypted sections). It
	// merges the sections of every update the client accepted, so a partial
	// response never drops a section an earlier one supplied.
	Payload json.RawMessage
	// Etag is the HTTP ETag for the payload, enabling conditional requests after a restart.
	Etag string
	// DateUpdated is the payload's dateUpdated: when GrowthBook last changed the
	// data this entry holds, or zero when the API supplied none. Unlike
	// UpdatedAt it orders the data itself, so a backend shared by several clients
	// can compare it to skip a write older than what it already stores.
	DateUpdated time.Time
	// UpdatedAt is when the SDK wrote this entry, in UTC. Backends without their
	// own expiry — a file, say — need it to age entries out, and it is what a
	// stale-while-revalidate policy would be built on.
	UpdatedAt time.Time
}

// FeatureCache is a pluggable backend for persisting feature data so it can
// survive restarts or be shared across instances (for example, a Redis-backed
// implementation). When configured via WithFeatureCache, the client seeds
// features from the cache on startup and writes back after every successful
// update.
//
// Implementations must be safe for concurrent use. Expiry (TTL) is the
// backend's responsibility; the SDK's data source already governs how often
// features are refreshed from the API.
//
// Each call gets a context bounded by featureCacheTimeout, so a backend that
// hangs (during an outage, say) cannot block startup or later updates;
// implementations should honour ctx.
//
// Both methods return a backend error so failures (e.g. a Redis outage) are
// distinct from a cache miss. The SDK never fails evaluation on a cache error:
// a failed Get on startup is logged and the client continues without a seed,
// and a failed Set is logged.
//
// A client never writes data older than it already had: it rejects older API
// responses and writes its updates in order. Clients sharing one backend,
// though, each write their own snapshot and the SDK does not coordinate them,
// so by default the last writer wins: a client that received older data — from
// a lagging CDN edge, say — can overwrite newer data another client wrote. The
// next update from that client, or a restarted client's first fetch, corrects
// it. A backend that must never go back to older data can compare
// FeatureCacheEntry.DateUpdated and skip older writes, atomically (in Redis, a
// Lua script); InMemoryFeatureCache does.
type FeatureCache interface {
	// Get returns the cached entry for key. found is false on a miss; a non-nil
	// error signals a backend failure (distinct from a miss).
	Get(ctx context.Context, key string) (entry *FeatureCacheEntry, found bool, err error)
	// Set stores entry under key, returning any backend error.
	Set(ctx context.Context, key string, entry *FeatureCacheEntry) error
}

// featureCacheTimeout bounds each FeatureCache call. Cache writes run while
// updates are serialized, so a backend that never returns would otherwise hold
// up every later update, and the first one would keep the data source from
// starting. A variable so tests can shorten it.
var featureCacheTimeout = 5 * time.Second

// InMemoryFeatureCache is a thread-safe, process-local FeatureCache. It is the
// default reference implementation; for sharing state across instances supply
// your own (for example, Redis-backed) implementation of FeatureCache.
type InMemoryFeatureCache struct {
	mu    sync.RWMutex
	store map[string]*FeatureCacheEntry
}

// NewInMemoryFeatureCache returns an empty in-memory FeatureCache.
func NewInMemoryFeatureCache() *InMemoryFeatureCache {
	return &InMemoryFeatureCache{store: make(map[string]*FeatureCacheEntry)}
}

// Get returns a copy of the stored entry, so callers cannot change the cached
// snapshot.
func (c *InMemoryFeatureCache) Get(_ context.Context, key string) (*FeatureCacheEntry, bool, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.store[key]
	return cloneFeatureCacheEntry(entry), ok, nil
}

// Set stores a copy of entry, so later changes to it do not reach the cache.
// Several clients in one process can share this cache, so it never goes back
// to older data: an entry whose DateUpdated is before the stored one's is
// skipped. Skipping is not an error. A zero DateUpdated is unknown and always
// written.
func (c *InMemoryFeatureCache) Set(_ context.Context, key string, entry *FeatureCacheEntry) error {
	clone := cloneFeatureCacheEntry(entry)
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.store[key]; ok && old != nil && clone != nil &&
		!clone.DateUpdated.IsZero() && clone.DateUpdated.Before(old.DateUpdated) {
		return nil
	}
	c.store[key] = clone
	return nil
}

func cloneFeatureCacheEntry(entry *FeatureCacheEntry) *FeatureCacheEntry {
	if entry == nil {
		return nil
	}
	clone := *entry
	clone.Payload = slices.Clone(entry.Payload)
	return &clone
}

// cacheSections pairs each payload section's plaintext and encrypted keys. The
// two are alternative encodings of one section, so they are replaced together.
var cacheSections = [...]struct{ plain, encrypted string }{
	{"features", "encryptedFeatures"},
	{"savedGroups", "encryptedSavedGroups"},
	{"contextualBandits", "encryptedContextualBandits"},
	{"interleavings", "encryptedInterleavings"},
}

// appliedSections reports which payload sections an update applied.
// interleavings is set when the client replaced its interleavings, or dropped
// them because the update carried features but no interleavings. experiments
// is set only when the client adopted the update's auto
// experiments, i.e. they were present, decrypted and not null.
// experimentsCleared is set when the update reset the client's payload JSON
// (an update built from Go values), which drops its auto experiments.
type appliedSections struct {
	features, savedGroups, bandits, interleavings, experiments, experimentsCleared bool
}

// experimentKeys are the auto experiments' plaintext and encrypted keys. Like
// the client's payload JSON, the snapshot keeps the previous experiments unless
// the client adopted the update's.
var experimentKeys = [...]string{"experiments", "encryptedExperiments"}

// isCacheSectionKey reports whether key belongs to a section that
// mergeCacheSnapshot merges on its own rather than copying from the update.
func isCacheSectionKey(key string) bool {
	if key == "dateUpdated" || slices.Contains(experimentKeys[:], key) {
		return true
	}
	for _, s := range cacheSections {
		if key == s.plain || key == s.encrypted {
			return true
		}
	}
	return false
}

// mergeCacheSnapshot overlays the sections an update applied onto snapshot,
// mirroring how the client applied them: an applied section replaces both of
// its keys with those in fields, and an unapplied one keeps the snapshot's.
// The remaining top-level fields follow the client's payload JSON: auto
// experiments are replaced only when the client adopted the update's (an
// empty, undecryptable or null section keeps the previous ones), and any other
// field comes from the latest update.
// A nil fields means the update had no raw payload; its applied sections are
// dropped, since the snapshot can no longer reproduce them. Experiments are
// dropped too when the update cleared the client's, so a later update cannot
// bring back experiments the client no longer has.
func mergeCacheSnapshot(snapshot, fields map[string]json.RawMessage, applied appliedSections) map[string]json.RawMessage {
	if snapshot == nil {
		snapshot = make(map[string]json.RawMessage)
	}
	if applied.experimentsCleared {
		for _, key := range experimentKeys {
			delete(snapshot, key)
		}
	}
	flags := [...]bool{applied.features, applied.savedGroups, applied.bandits, applied.interleavings}
	for i, s := range cacheSections {
		if !flags[i] {
			continue
		}
		for _, key := range [...]string{s.plain, s.encrypted} {
			if v, ok := fields[key]; ok {
				snapshot[key] = v
			} else {
				delete(snapshot, key)
			}
		}
	}
	if fields != nil {
		for key := range snapshot {
			if !isCacheSectionKey(key) {
				delete(snapshot, key)
			}
		}
		for key, v := range fields {
			if !isCacheSectionKey(key) {
				snapshot[key] = v
			}
		}
		if applied.experiments {
			for _, key := range experimentKeys {
				if v, ok := fields[key]; ok {
					snapshot[key] = v
				} else {
					delete(snapshot, key)
				}
			}
		}
		if v, ok := fields["dateUpdated"]; ok {
			snapshot["dateUpdated"] = v
		} else {
			delete(snapshot, "dateUpdated")
		}
	}
	return snapshot
}

// setSnapshotDateUpdated sets snapshot's dateUpdated to date, or removes it
// when date is zero (unknown), as the client holds no date then either.
func setSnapshotDateUpdated(snapshot map[string]json.RawMessage, date time.Time) error {
	if date.IsZero() {
		delete(snapshot, "dateUpdated")
		return nil
	}
	v, err := json.Marshal(date)
	if err != nil {
		return err
	}
	snapshot["dateUpdated"] = v
	return nil
}

// snapshotHasFeatures reports whether snapshot holds a features section. A
// snapshot without one is not written: a client seeded from it would start
// with no features at all.
func snapshotHasFeatures(snapshot map[string]json.RawMessage) bool {
	_, plain := snapshot["features"]
	_, encrypted := snapshot["encryptedFeatures"]
	return plain || encrypted
}
