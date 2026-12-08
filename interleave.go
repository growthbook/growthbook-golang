package growthbook

import (
	"encoding/json"
	"errors"
	"fmt"
)

const interleaveFeaturePrefix = "$interleave:"

// InterleavingVariation is one ranker of an interleaving experiment as the
// SDK payload carries it.
type InterleavingVariation struct {
	// Key is the variation reported on exposures
	Key string `json:"key"`
	// Config is the ranker's config as the JSON authored in GrowthBook. It is
	// kept as JSON and decoded straight into the caller's config type, so
	// nothing is lost on the way, e.g. the digits of a 64-bit id.
	Config json.RawMessage `json:"config,omitempty"`
}

// InterleaveRanker is one ranker of an interleaving experiment: its key, which
// is the variation reported on exposures, and its config decoded into C, the
// type your ranking code reads.
type InterleaveRanker[C any] struct {
	Key    string
	Config C
}

// InterleavingDefinition is an interleaving experiment as the SDK payload
// carries it.
type InterleavingDefinition struct {
	TrackingKey   string                  `json:"trackingKey"`
	HashAttribute string                  `json:"hashAttribute"`
	Seed          string                  `json:"seed"`
	Variations    []InterleavingVariation `json:"variations"`
}

// InterleavingDefinitions maps interleaving experiment keys to their
// definitions.
type InterleavingDefinitions map[string]InterleavingDefinition

// UnmarshalJSON decodes leniently, like ContextualBanditDefinitions, so a bad
// section can't block the payload it arrived with: a section that isn't an
// object yields an empty map, and a field of the wrong type is left empty.
func (defs *InterleavingDefinitions) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		*defs = InterleavingDefinitions{}
		return nil
	}
	out := make(InterleavingDefinitions, len(raw))
	for key, rawDef := range raw {
		var def InterleavingDefinition
		_ = json.Unmarshal(rawDef, &def)
		out[key] = def
	}
	*defs = out
	return nil
}

// decryptInterleavings decrypts and parses an encryptedInterleavings section.
func (client *Client) decryptInterleavings(encrypted string) (InterleavingDefinitions, error) {
	plain, err := client.data.decrypt(encrypted)
	if err != nil {
		return nil, fmt.Errorf("decrypt interleavings: %w", err)
	}
	var defs InterleavingDefinitions
	if err := json.Unmarshal([]byte(plain), &defs); err != nil {
		return nil, fmt.Errorf("parse interleavings: %w", err)
	}
	return defs, nil
}

// InterleaveRankers returns the rankers of every interleaving experiment in
// the SDK payload, keyed by experiment key, with the control ranker first and
// each config decoded into C.
//
// It is for pre-computing rankings in a background job, which has no user to
// call [Interleave] for. Nothing is evaluated and nothing is reported: this is
// every ranker that could be served to someone, not what a given user gets.
// It returns an empty map until a payload has loaded.
//
// An experiment is left out when it doesn't have exactly two rankers, or when
// its "$interleave:" feature isn't in the payload, since it can't be
// interleaved then. One whose config doesn't decode into C is left out too,
// and named in the error, which doesn't stop the others from being returned.
// Use [InterleaveRankersForKey] when experiments have different config types.
//
// The server sends interleavings only to SDK connections whose SDK version
// supports them.
//
// Every call decodes the configs anew, so the result is the caller's own.
func InterleaveRankers[C any](client *Client) (map[string][]InterleaveRanker[C], error) {
	client.data.mu.RLock()
	stored := make(map[string][]InterleavingVariation, len(client.data.interleavings))
	for key := range client.data.interleavings {
		if variations := client.data.interleaveRankers(key); variations != nil {
			stored[key] = variations
		}
	}
	client.data.mu.RUnlock()
	out := make(map[string][]InterleaveRanker[C], len(stored))
	var errs []error
	for key, variations := range stored {
		rankers, err := decodeInterleaveRankers[C](key, variations)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out[key] = rankers
	}
	return out, errors.Join(errs...)
}

// InterleaveRankersForKey returns the rankers of one interleaving experiment,
// as [InterleaveRankers] does. It returns nil when the experiment isn't in the
// payload, and an error when a config doesn't decode into C.
func InterleaveRankersForKey[C any](client *Client, key string) ([]InterleaveRanker[C], error) {
	client.data.mu.RLock()
	variations := client.data.interleaveRankers(key)
	client.data.mu.RUnlock()
	if variations == nil {
		return nil, nil
	}
	return decodeInterleaveRankers[C](key, variations)
}

// interleaveRankers returns the client's own rankers and needs d.mu held. A
// payload replaces them rather than changing them, so they can be read after
// the lock is released.
func (d *data) interleaveRankers(key string) []InterleavingVariation {
	def, ok := d.interleavings[key]
	if !ok || len(def.Variations) != 2 {
		return nil
	}
	if _, ok := d.features[interleaveFeaturePrefix+key]; !ok {
		return nil
	}
	return def.Variations
}

func decodeInterleaveRankers[C any](key string, variations []InterleavingVariation) ([]InterleaveRanker[C], error) {
	rankers := make([]InterleaveRanker[C], len(variations))
	for i, v := range variations {
		config, err := decodeRankerConfig[C](v)
		if err != nil {
			return nil, fmt.Errorf("growthbook: config of ranker %q of interleaving %q: %w", v.Key, key, err)
		}
		rankers[i] = InterleaveRanker[C]{Key: v.Key, Config: config}
	}
	return rankers, nil
}

// decodeRankerConfig decodes a ranker's JSON config into a new C, so no
// caller shares a config with another. A ranker without a config gets the
// zero C.
func decodeRankerConfig[C any](v InterleavingVariation) (C, error) {
	var config C
	if len(v.Config) == 0 {
		return config, nil
	}
	err := json.Unmarshal(v.Config, &config)
	return config, err
}
