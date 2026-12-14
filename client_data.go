package growthbook

import (
	"context"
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
	// dsCancel cancels the context the data source was started with. Set
	// once in NewClient, before the data source starts.
	dsCancel       context.CancelFunc
	dsStartWait    chan struct{}
	dsStartErr     error
	plugins        []Plugin
	subscribers    subscriberRegistry
	refreshHandler FeaturesRefreshHandler

	// savedGroupsFromCode and banditsFromCode mark sections set from Go
	// values, which payloadJSON doesn't hold
	savedGroupsFromCode bool
	banditsFromCode     bool

	featureCache FeatureCache
	// seededEtag is the etag of the cache entry that actually seeded this client
	// on startup, or "" when nothing was seeded. The poll data source reuses it
	// for a conditional first request.
	seededEtag string

	// updateMu serializes updates with their cache writes, so accepted updates
	// reach the cache in the order they were applied. Lock order: updateMu
	// before mu. Evaluation only takes mu, so a slow cache never blocks it.
	updateMu sync.Mutex
	// cacheSnapshot merges the raw sections of every accepted update — what the
	// cache should hold — and cacheEtag is the latest known etag. Both are
	// guarded by updateMu.
	cacheSnapshot map[string]json.RawMessage
	cacheEtag     string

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

func newData() *data {
	return &data{
		dsStartWait:    make(chan struct{}),
		apiHost:        defaultApiHost,
		httpClient:     http.DefaultClient,
		requestTimeout: defaultRequestTimeout,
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

func (d *data) getFeatureCache() FeatureCache {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.featureCache
}

func (d *data) getSeededEtag() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.seededEtag
}

// cacheKey identifies this client's feature data in a FeatureCache. Keyed by
// API host and client key so distinct endpoints never collide.
func (d *data) cacheKey() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.apiHost + "::" + d.clientKey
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

func (d *data) getRefreshHandler() FeaturesRefreshHandler {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.refreshHandler
}
