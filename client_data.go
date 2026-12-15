package growthbook

import (
	"container/list"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/growthbook/growthbook-golang/internal/condition"
)

type data struct {
	mu                sync.RWMutex
	features          FeatureMap
	savedGroups       condition.SavedGroups
	contextualBandits ContextualBanditDefinitions
	interleavings     InterleavingDefinitions
	// payloadJSON is the decrypted payload as JSON values, when the features
	// came from JSON. ReducePayload reads it.
	payloadJSON    map[string]any
	dateUpdated    time.Time
	apiHost        string
	clientKey      string
	decryptionKey  string
	httpClient     *http.Client
	requestTimeout time.Duration
	dataSource     DataSource
	dsStarted      bool
	dsStartWait    chan struct{}
	dsStartErr     error
	plugins        []Plugin
	subscribers    subscriberRegistry
	refreshHandler FeaturesRefreshHandler

	// savedGroupsFromCode and banditsFromCode mark sections set from Go
	// values, which payloadJSON doesn't hold
	savedGroupsFromCode bool
	banditsFromCode     bool

	// remoteEvalCache maps a remote-eval cache key (derived from the relevant
	// attributes) to its list element; remoteEvalOrder orders entries by fetch
	// time so the cache can be bounded by evicting the oldest-fetched entries.
	// Shared across child clients so requests with the same attributes reuse
	// one remote fetch.
	remoteEvalCache map[string]*list.Element
	remoteEvalOrder *list.List
	// remoteEvalCalls holds the in-flight fetch per key, so concurrent callers
	// share one request and its outcome, including a failure.
	remoteEvalCallsMu sync.Mutex
	remoteEvalCalls   map[string]*remoteEvalCall
	// remoteEvalSeq numbers remote-eval requests in the order they start, so a
	// slow older response cannot replace a newer one for the same key.
	remoteEvalSeq atomic.Uint64

	// now returns the current time; overridable in tests for TTL checks.
	now func() time.Time

	// remoteGroups are the saved groups' remote groups, listed once per
	// payload; savedGroupsVersion counts saved group updates, so a lookup can
	// tell the payload changed while it ran
	remoteGroups       []condition.RemoteGroup
	savedGroupsVersion uint64
	// warnedMissingRemoteGroupIDs is set once the missing ids warning is
	// logged, for the client and all its children
	warnedMissingRemoteGroupIDs atomic.Bool
	// warnedNoInterleaveConsumer is set once the warning that interleave
	// exposures go nowhere is logged, for the client and all its children
	warnedNoInterleaveConsumer atomic.Bool
	// warnedInterleaveRemoteEval is set once the warning that Interleave
	// doesn't support remote evaluation is logged, for the client and all its
	// children
	warnedInterleaveRemoteEval atomic.Bool
}

// setSavedGroups replaces the saved groups. Call it with the lock held, or
// before the client is shared.
func (d *data) setSavedGroups(groups condition.SavedGroups) {
	d.savedGroups = groups
	d.remoteGroups = groups.RemoteGroups()
	d.savedGroupsVersion++
}

// getRemoteGroups returns the payload's remote saved groups and the saved
// groups version they belong to
func (d *data) getRemoteGroups() ([]condition.RemoteGroup, uint64) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.remoteGroups, d.savedGroupsVersion
}

// remoteEvalCall is a remote-eval fetch shared by every caller that asks for
// the same key while it is in flight. done is closed once features and err are
// set; they are read-only afterwards.
type remoteEvalCall struct {
	done     chan struct{}
	features FeatureMap
	// stored is whether the fetched response was cached, rather than
	// discarded for newer features a later-started request already cached
	stored      bool
	dateUpdated time.Time
	err         error
}

// remoteEvalEntry is a cached server-evaluated feature set with its fetch time.
type remoteEvalEntry struct {
	key       string
	features  FeatureMap
	fetchedAt time.Time
	seq       uint64 // start order of the request that produced the entry
}

func newData() *data {
	return &data{
		dsStartWait:    make(chan struct{}),
		apiHost:        defaultApiHost,
		httpClient:     http.DefaultClient,
		requestTimeout: defaultRequestTimeout,
		now:            time.Now,
	}
}

func (d *data) getDateUpdated() time.Time {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.dateUpdated
}

func (d *data) getFeatures() FeatureMap {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.features
}

// getReducibleJSON returns the payload JSON that ReducePayload reduces: the
// stored JSON, with the saved groups and contextual bandits set from Go values
// in place of its sections, since evaluation uses those. It's nil when the
// features were set from Go values. It also returns the payload's remote
// groups and saved groups version, read under the same lock, so remote group
// ids can be checked against the payload being reduced.
func (d *data) getReducibleJSON() (map[string]any, []condition.RemoteGroup, uint64, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	payload, err := d.reducibleJSON()
	return payload, d.remoteGroups, d.savedGroupsVersion, err
}

// reducibleJSON is getReducibleJSON without the lock
func (d *data) reducibleJSON() (map[string]any, error) {
	if d.payloadJSON == nil {
		return nil, nil
	}
	payload := make(map[string]any, len(d.payloadJSON))
	for k, v := range d.payloadJSON {
		payload[k] = v
	}
	if d.savedGroupsFromCode {
		delete(payload, "savedGroups")
		if d.savedGroups != nil {
			groups, err := d.savedGroups.JSONValue()
			if err != nil {
				return nil, err
			}
			payload["savedGroups"] = groups
		}
	}
	if d.banditsFromCode {
		delete(payload, "contextualBandits")
		if d.contextualBandits != nil {
			bandits, err := jsonValue(d.contextualBandits)
			if err != nil {
				return nil, err
			}
			payload["contextualBandits"] = bandits
		}
	}
	return payload, nil
}

// jsonValue converts a Go value to its decoded JSON form.
func jsonValue(v any) (any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	err = json.Unmarshal(data, &out)
	return out, err
}

func (d *data) getApiUrl() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.apiHost + "/api/features/" + d.clientKey
}

func (d *data) getSseUrl() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.apiHost + "/sub/" + d.clientKey
}

func (d *data) getEvalUrl() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.apiHost + "/api/eval/" + d.clientKey
}

func (d *data) getRemoteEval(key string) (*remoteEvalEntry, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	elem, ok := d.remoteEvalCache[key]
	if !ok {
		return nil, false
	}
	return elem.Value.(*remoteEvalEntry), true
}

// setRemoteEval stores features fetched by request seq under key as the most
// recently fetched entry, and returns the features now cached for key and
// whether it stored them. A response from a request that started before the
// cached entry's request is discarded, so the newer cached features are
// returned instead, and stored is false. When
// maxSize > 0 the oldest-fetched entries are evicted to keep the cache bounded.
// Reads do not affect eviction order.
func (d *data) setRemoteEval(key string, features FeatureMap, seq uint64, maxSize int) (FeatureMap, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.remoteEvalCache == nil {
		d.remoteEvalCache = make(map[string]*list.Element)
		d.remoteEvalOrder = list.New()
	}
	if elem, ok := d.remoteEvalCache[key]; ok {
		if cached := elem.Value.(*remoteEvalEntry); cached.seq > seq {
			return cached.features, false
		}
		// Replace the pointer instead of mutating in place: getRemoteEval hands
		// the entry to callers that read it after releasing the RLock, so the
		// entry must be an immutable snapshot.
		elem.Value = &remoteEvalEntry{key: key, features: features, fetchedAt: d.now(), seq: seq}
		d.remoteEvalOrder.MoveToFront(elem)
		return features, true
	}
	elem := d.remoteEvalOrder.PushFront(&remoteEvalEntry{key: key, features: features, fetchedAt: d.now(), seq: seq})
	d.remoteEvalCache[key] = elem

	for maxSize > 0 && len(d.remoteEvalCache) > maxSize {
		back := d.remoteEvalOrder.Back()
		if back == nil {
			break
		}
		evicted := back.Value.(*remoteEvalEntry)
		d.remoteEvalOrder.Remove(back)
		delete(d.remoteEvalCache, evicted.key)
	}
	return features, true
}

func (d *data) getDsStartErr() error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.dsStartErr
}

func (d *data) getDsStarted() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.dsStarted
}

func (d *data) getPlugins() []Plugin {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.plugins
}

func (d *data) getClientKey() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.clientKey
}

type dataUpdate func(*data) error

func (d *data) withLock(f dataUpdate) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return f(d)
}

func (d *data) decrypt(encrypted string) (string, error) {
	d.mu.RLock()
	key := d.decryptionKey
	d.mu.RUnlock()
	if key == "" {
		return "", ErrNoDecryptionKey
	}
	return decrypt(encrypted, key)
}

// joinRemoteEvalCall returns the in-flight call for key, or starts a new one.
// leader is true for the caller that must perform the fetch.
func (d *data) joinRemoteEvalCall(key string) (call *remoteEvalCall, leader bool) {
	d.remoteEvalCallsMu.Lock()
	defer d.remoteEvalCallsMu.Unlock()
	if call, ok := d.remoteEvalCalls[key]; ok {
		return call, false
	}
	if d.remoteEvalCalls == nil {
		d.remoteEvalCalls = make(map[string]*remoteEvalCall)
	}
	call = &remoteEvalCall{done: make(chan struct{})}
	d.remoteEvalCalls[key] = call
	return call, true
}

// finishRemoteEvalCall publishes the call's outcome to its waiters and lets the
// next caller for key start a fresh fetch.
func (d *data) finishRemoteEvalCall(key string, call *remoteEvalCall) {
	d.remoteEvalCallsMu.Lock()
	delete(d.remoteEvalCalls, key)
	d.remoteEvalCallsMu.Unlock()
	close(call.done)
}

func (d *data) getRefreshHandler() FeaturesRefreshHandler {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.refreshHandler
}
