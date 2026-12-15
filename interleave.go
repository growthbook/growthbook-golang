package growthbook

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/growthbook/growthbook-golang/internal/value"
)

const interleaveFeaturePrefix = "$interleave:"

// EventInterleaveExposure is the event name interleaved impressions are
// dispatched under on the event-logger channel, matching the JS SDK's
// EVENT_INTERLEAVE_EXPOSURE.
const EventInterleaveExposure = "Interleave Exposure"

// ErrInterleaveItemID is returned by [Interleave] when GetItemID is not set
// and the item type has no default id.
var ErrInterleaveItemID = errors.New("growthbook: interleave needs GetItemID for items that are not strings, integers or structs with an id field")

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

// InterleavedItem describes one item of an interleaved list.
type InterleavedItem struct {
	ItemID string `json:"itemId"`
	// Variation is the key of the ranker that drafted the item. It is
	// arbitrary for a tie, since both rankers picked the item.
	Variation string `json:"variation"`
	// Position is the item's 0-based index in the list
	Position int `json:"position"`
	// Competitive is false for ties, for items left after one ranker ran out
	// and for MaxItems fills. The analysis only counts competitive items.
	Competitive bool `json:"competitive"`
}

// InterleaveExposure records one interleaved impression.
type InterleaveExposure struct {
	// Timestamp is in milliseconds since the Unix epoch
	Timestamp int64 `json:"timestamp"`
	// ExperimentID is the interleaving's tracking key
	ExperimentID  string            `json:"experimentId"`
	RankingID     string            `json:"rankingId"`
	HashAttribute string            `json:"hashAttribute"`
	HashValue     string            `json:"hashValue"`
	Items         []InterleavedItem `json:"items"`
}

// InterleaveExposureCallback is called once per interleaved impression, with
// no deduplication. The last argument is the client's extra data. It runs on
// the goroutine that called [Interleave], so it should return quickly, and
// it is called concurrently when Interleave is.
type InterleaveExposureCallback func(context.Context, *InterleaveExposure, any)

// InterleaveOptions configures one [Interleave] call. T is the item type and
// C the ranker config type, which each ranker's JSON config is decoded into.
type InterleaveOptions[T, C any] struct {
	// Key is the interleaving experiment's key
	Key string
	// GetList returns the ranked list for a ranker's config. It is called
	// for both rankers at the same time, the second on its own goroutine, so
	// what it shares between the two calls must be safe for concurrent use.
	// Interleave waits for both calls, so GetList should stop when ctx is
	// cancelled, which the second ranker's is once the first has failed.
	GetList func(ctx context.Context, config C) ([]T, error)
	// FallbackConfig is the config GetList gets when no ranker's config can
	// be used: the interleaving isn't in the payload, e.g. before it starts
	// or after it stops, or the config of the ranker to serve doesn't decode
	// into C. Left unset, that is the zero value of C, so set it unless
	// GetList ranks sensibly with a zero config.
	FallbackConfig C
	// RankingID identifies one query or impression. It seeds the draft, so
	// reusing it, e.g. across pages, replays the same list. Defaults to a
	// random UUID.
	RankingID string
	// Disabled skips interleaving for this call, e.g. for a sort the user
	// selected, and serves the first ranker's list.
	Disabled bool
	// GetItemID returns an item's id, which must not be empty. It is called
	// for every item of both lists, so it should be cheap. It can be left nil
	// when T is a string or integer type, which are their own ids, or a
	// struct, or pointer to one, with a string or integer id field: the field
	// tagged `json:"id"`, or else the one named ID or Id.
	GetItemID func(item T) string
	// MaxItems caps the returned list. Zero or less means no cap.
	MaxItems int
}

// InterleaveTrackingProps are the properties to send with engagement events
// on an interleaved list, next to the item's id as "item_id". Both are empty
// when the list was not interleaved.
type InterleaveTrackingProps struct {
	ExperimentID string `json:"experiment_id,omitempty"`
	RankingID    string `json:"ranking_id,omitempty"`
}

// EventProperties returns the properties to log with an engagement event on
// one item of the list, e.g. a click: the item's id and, when the list was
// interleaved, the experiment and ranking ids the analysis joins on.
//
//	client.LogEvent(ctx, "Product Clicked", res.EventProperties(product.ID))
func (r *InterleaveResult[T]) EventProperties(itemID string) EventProperties {
	props := EventProperties{"item_id": itemID}
	if r.TrackingProps.ExperimentID != "" {
		props["experiment_id"] = r.TrackingProps.ExperimentID
	}
	if r.TrackingProps.RankingID != "" {
		props["ranking_id"] = r.TrackingProps.RankingID
	}
	return props
}

// InterleaveResult is the outcome of an [Interleave] call.
type InterleaveResult[T any] struct {
	// Result is the list to show, in order. Don't re-sort or filter it. When
	// it was not interleaved, it shares its items with the list GetList
	// returned.
	Result []T
	// InExperiment is true when Result was interleaved from both rankers
	InExperiment bool
	// Variation is the key of the ranker whose list was served when it was
	// not interleaved. Empty when interleaved, or when the fallback config
	// was used.
	Variation string
	// Reason says why Result was not interleaved. Empty when it was.
	Reason        InterleaveReason
	RankingID     string
	TrackingProps InterleaveTrackingProps
}

// InterleaveReason is why an [Interleave] call served one ranker's list
// instead of interleaving.
type InterleaveReason string

const (
	// InterleaveReasonDisabled: the call set Disabled, or the client is
	// disabled or in QA mode
	InterleaveReasonDisabled InterleaveReason = "disabled"
	// InterleaveReasonNoExperiment: the experiment is not in the payload, or
	// doesn't have two rankers. Check the key, that the payload has loaded
	// and that the SDK connection supports interleaving.
	InterleaveReasonNoExperiment InterleaveReason = "noExperiment"
	// InterleaveReasonNotTargeted: the experiment's targeting or coverage
	// doesn't include the user, or its flag is missing or names a ranker
	// to serve
	InterleaveReasonNotTargeted InterleaveReason = "notTargeted"
	// InterleaveReasonNoHashAttribute: the client has no value for the
	// experiment's hash attribute, e.g. it was called without the user's
	// attributes
	InterleaveReasonNoHashAttribute InterleaveReason = "noHashAttribute"
	// InterleaveReasonInvalidConfig: a ranker's config doesn't decode into
	// the config type
	InterleaveReasonInvalidConfig InterleaveReason = "invalidConfig"
	// InterleaveReasonRankerFailed: GetList failed for the second ranker
	InterleaveReasonRankerFailed InterleaveReason = "rankerFailed"
	// InterleaveReasonNoItemID: an item has an empty id
	InterleaveReasonNoItemID InterleaveReason = "noItemId"
)

// Interleave merges the lists of an interleaving experiment's two rankers
// into one with team-draft interleaving, and reports the impression to the
// exposure callback and the event logger. The same payload and RankingID
// always give the same order.
//
// The list is not interleaved, and nothing is reported, when the experiment
// is not in the payload, its targeting excludes the user, the user has no
// hash attribute, the client is disabled or in QA mode, the second ranker
// fails or an item has no id. Then one ranker's list is served and the
// result's Reason says why: the first ranker's, the one the experiment's flag
// names, or the fallback config's when the experiment is not in the payload
// or the ranker's config doesn't decode.
//
// It returns an error when the list it has to serve cannot be fetched, i.e.
// when GetList fails for the ranker being served, when GetList or GetItemID
// panics, and when the arguments are invalid.
//
// Interleave is safe for concurrent use.
func Interleave[T, C any](ctx context.Context, client *Client, opts InterleaveOptions[T, C]) (res *InterleaveResult[T], err error) {
	if ctx == nil {
		return nil, errors.New("growthbook: interleave needs a context")
	}
	if client == nil {
		return nil, errors.New("growthbook: interleave needs a client")
	}
	if opts.GetList == nil {
		return nil, errors.New("growthbook: interleave needs GetList")
	}
	// A panic in GetList or GetItemID is the caller's code failing, which
	// must not take the request down with it. The second ranker's is
	// recovered where it runs, since that one only costs the interleaving.
	defer func() {
		if r := recover(); r != nil {
			client.logger.ErrorContext(ctx, "Interleave panicked", "key", opts.Key, "error", r, "stack", string(debug.Stack()))
			res, err = nil, fmt.Errorf("growthbook: interleave panicked: %v", r)
		}
	}()
	// Ids are read through a pointer into the list, so that reading a struct
	// item's id field doesn't copy the item to the heap
	var getItemID func(*T) string
	if custom := opts.GetItemID; custom != nil {
		getItemID = func(item *T) string { return custom(*item) }
	} else if getItemID = defaultItemID[T](); getItemID == nil {
		return nil, ErrInterleaveItemID
	}
	rankingID := opts.RankingID
	if rankingID == "" {
		if rankingID, err = newUUID(); err != nil {
			return nil, err
		}
	}

	// Remote evaluation loads no interleaving definitions, so every call
	// falls back to the default ranker: say so once rather than silently
	if client.remoteEval && client.data.warnedInterleaveRemoteEval.CompareAndSwap(false, true) {
		client.logger.WarnContext(ctx, "Interleave is not supported with remote evaluation: no interleaving definitions are loaded, so lists are never interleaved",
			"key", opts.Key)
	}

	// One snapshot of the definitions and the features, so a payload update
	// during the call can't pair a definition with another payload's flag
	e, plugins := client.evaluator(ctx)
	def := e.interleavings[opts.Key]
	variations := def.Variations

	// The list is GetList's own, so its capacity is cut to its length: an
	// append to the result then can't write into the ranker's list
	capItems := func(items []T) []T {
		n := len(items)
		if opts.MaxItems > 0 && n > opts.MaxItems {
			n = opts.MaxItems
		}
		return items[:n:n]
	}
	notInterleaved := func(variation string, reason InterleaveReason, items []T) *InterleaveResult[T] {
		return &InterleaveResult[T]{Result: capItems(items), Variation: variation, Reason: reason, RankingID: rankingID}
	}
	// Serves one ranker's list, or the fallback config's for index -1
	serve := func(index int, reason InterleaveReason) (*InterleaveResult[T], error) {
		config, variation := opts.FallbackConfig, ""
		if index >= 0 {
			decoded, err := decodeRankerConfig[C](variations[index])
			if err != nil {
				client.logger.ErrorContext(ctx, "Interleave ranker config doesn't fit the config type, serving the fallback config",
					"key", opts.Key, "ranker", variations[index].Key, "error", err)
				reason = InterleaveReasonInvalidConfig
			} else {
				config, variation = decoded, variations[index].Key
			}
		}
		items, err := opts.GetList(ctx, config)
		if err != nil {
			return nil, err
		}
		return notInterleaved(variation, reason, items), nil
	}
	first := -1
	if len(variations) > 0 {
		first = 0
	}

	// QA mode and a disabled client stop experiments, but not the forced rule
	// the flag serves interleaving with
	if opts.Disabled || !client.enabled || client.qaMode {
		return serve(first, InterleaveReasonDisabled)
	}
	// If the interleaving has less than 2 variations, serve the fallback config
	if len(variations) != 2 {
		return serve(-1, InterleaveReasonNoExperiment)
	}

	flagValue := e.evalFeature(interleaveFeaturePrefix + opts.Key).Value
	client.fireTracking(ctx, &e, plugins)
	hashValue, hasHashValue := interleaveHashValue(client.attributes[def.HashAttribute])
	if flag, ok := flagValue.(map[string]any); !ok || !truthy(flag["interleave"]) {
		// Without the hash attribute the flag's rule is skipped too, and the
		// missing attribute is the cause worth reporting
		reason := InterleaveReasonNotTargeted
		if !hasHashValue {
			reason = InterleaveReasonNoHashAttribute
		}
		// A flag that isn't interleaving serves its value, a ranker's key
		if key, ok := flagValue.(string); ok {
			return serve(variationIndex(variations, key), reason)
		}
		return serve(0, reason)
	}
	if !hasHashValue {
		return serve(0, InterleaveReasonNoHashAttribute)
	}

	control, err := decodeRankerConfig[C](variations[0])
	if err != nil {
		return serve(0, InterleaveReasonInvalidConfig)
	}
	treatment, err := decodeRankerConfig[C](variations[1])
	if err != nil {
		client.logger.ErrorContext(ctx, "Interleave ranker config doesn't fit the config type, serving the first ranker",
			"key", opts.Key, "ranker", variations[1].Key, "error", err)
		return serve(0, InterleaveReasonInvalidConfig)
	}

	lists, treatmentErr, err := fetchRankerLists(ctx, opts.GetList, control, treatment)
	if err != nil {
		// The first ranker is the default, so nothing is left to serve
		return nil, err
	}
	if treatmentErr != nil {
		// A broken ranker shouldn't take the other one's list down with it
		client.logger.ErrorContext(ctx, "Interleave ranker failed, serving the first ranker",
			"key", opts.Key, "ranker", variations[1].Key, "error", treatmentErr)
		return notInterleaved(variations[0].Key, InterleaveReasonRankerFailed, lists[0]), nil
	}

	// Every item needs an id, but a capped draft only reads the ids at the
	// top of each list, so only those are kept: memory follows MaxItems, not
	// the length of the lists.
	var ids [2]draftIDs
	for ranker, items := range lists {
		items := items
		known := make([]string, draftReach(len(items), opts.MaxItems))
		for i := range items {
			id := getItemID(&items[i])
			if id == "" {
				client.logger.ErrorContext(ctx, "Interleave needs an id for every item, serving the first ranker", "key", opts.Key)
				return notInterleaved(variations[0].Key, InterleaveReasonNoItemID, lists[0]), nil
			}
			if i < len(known) {
				known[i] = id
			}
		}
		ids[ranker] = draftIDs{known: known, size: len(items), rest: func(i int) string { return getItemID(&items[i]) }}
	}

	coin := newInterleaveCoin(def.Seed, rankingID)
	picks := teamDraft(ids, coin.firstPicker, opts.MaxItems)

	items := make([]T, len(picks))
	meta := make([]InterleavedItem, len(picks))
	for position, pick := range picks {
		items[position] = lists[pick.ranker][pick.index]
		meta[position] = InterleavedItem{
			ItemID:      ids[pick.ranker].at(pick.index),
			Variation:   variations[pick.ranker].Key,
			Position:    position,
			Competitive: pick.competitive,
		}
	}

	client.reportInterleaveExposure(ctx, plugins, &InterleaveExposure{
		Timestamp:     time.Now().UnixMilli(),
		ExperimentID:  def.TrackingKey,
		RankingID:     rankingID,
		HashAttribute: def.HashAttribute,
		HashValue:     hashValue,
		Items:         meta,
	})

	return &InterleaveResult[T]{
		Result:       items,
		InExperiment: true,
		RankingID:    rankingID,
		TrackingProps: InterleaveTrackingProps{
			ExperimentID: def.TrackingKey,
			RankingID:    rankingID,
		},
	}, nil
}

// draftPick is one item of a drafted list: the ranker it came from and its
// index in that ranker's list.
type draftPick struct {
	ranker, index int
	competitive   bool
}

// draftIDs is one ranker's list as the draft reads it: the ids of its items.
// The ids at the top of the list are in known, and rest gives the others.
type draftIDs struct {
	known []string
	size  int
	rest  func(index int) string
}

func (d *draftIDs) at(index int) string {
	if index < len(d.known) {
		return d.known[index]
	}
	return d.rest(index)
}

// draftReach is how far into a list of size items a draft capped at maxItems
// reads, unless the list repeats an item. A ranker only passes items that are
// placed, and no more than maxItems are.
func draftReach(size, maxItems int) int {
	if maxItems > 0 && maxItems < size {
		return maxItems + 1
	}
	return size
}

// teamDraft merges two rankers' lists. Each round both rankers pick their
// highest item that isn't placed yet, in the order firstPicker gives for the
// round: 0 when the first ranker picks first. maxItems caps the result when
// positive.
func teamDraft(ids [2]draftIDs, firstPicker func(round int) int, maxItems int) []draftPick {
	size := ids[0].size + ids[1].size
	if maxItems > 0 && maxItems < size {
		size = maxItems
	}
	picks := make([]draftPick, 0, size)
	taken := make(map[string]struct{}, size)
	var cursors [2]int

	// The index of the ranker's highest item that isn't placed, or -1. A
	// cursor only moves forward, so the draft reads each list once.
	next := func(ranker int) int {
		list, c := &ids[ranker], cursors[ranker]
		for c < list.size {
			if _, ok := taken[list.at(c)]; !ok {
				break
			}
			c++
		}
		cursors[ranker] = c
		if c == list.size {
			return -1
		}
		return c
	}
	// Moves the ranker past the item too, so next doesn't look it up again
	place := func(ranker, index int, competitive bool) {
		taken[ids[ranker].at(index)] = struct{}{}
		cursors[ranker] = index + 1
		picks = append(picks, draftPick{ranker, index, competitive})
	}
	// A round places two items, so it can't be run with one slot left
	capped := func(n int) bool {
		return maxItems > 0 && len(picks)+n > maxItems
	}

	for round := 0; ; round++ {
		a, b := next(0), next(1)
		if a < 0 || b < 0 {
			// One ranker is out of items. The other's remainder isn't
			// competitive, and needs no pick order.
			ranker, index := 0, a
			if a < 0 {
				ranker, index = 1, b
			}
			for ; index >= 0 && !capped(1); index = next(ranker) {
				place(ranker, index, false)
			}
			return picks
		}
		first := firstPicker(round)
		firstIndex, secondIndex := a, b
		if first == 1 {
			firstIndex, secondIndex = b, a
		}
		// A shared top is placed once and credited to neither ranker, so the
		// two items placed below are always distinct
		if ids[0].at(a) == ids[1].at(b) {
			if capped(1) {
				return picks
			}
			place(first, firstIndex, false)
			cursors[1-first] = secondIndex + 1
			continue
		}
		if capped(2) {
			// An earlier tie can leave a single slot. Filling it beats
			// returning a short list, and non-competitive keeps the fill out
			// of the analysis.
			if !capped(1) {
				place(first, firstIndex, false)
			}
			return picks
		}
		place(first, firstIndex, true)
		place(1-first, secondIndex, true)
	}
}

// interleaveCoin decides which ranker picks first in each round of a draft:
// one hash per round, split at the midpoint, so an even coin flip. It gives
// hash(seed, rankingID+":"+round, 2) < 0.5 without building the strings.
type interleaveCoin struct {
	// prefix is the hash state after the seed, the ranking id and ":"
	prefix uint32
}

func newInterleaveCoin(seed, rankingID string) interleaveCoin {
	return interleaveCoin{hashFnv32a(seed + rankingID + ":")}
}

func (c interleaveCoin) firstPicker(round int) int {
	var buf [20]byte
	h := fnv32aAddDigits(c.prefix, strconv.AppendInt(buf[:0], int64(round), 10))
	h = fnv32aAddDigits(fnv32aOffsetBasis, strconv.AppendUint(buf[:0], uint64(h), 10))
	if h%10000 < 5000 {
		return 0
	}
	return 1
}

// fnv32aAddDigits is fnv32aAdd for ASCII text
func fnv32aAddDigits(h uint32, digits []byte) uint32 {
	for _, d := range digits {
		h = (h ^ uint32(d)) * fnv32aPrime
	}
	return h
}

// fetchRankerLists gets both rankers' lists at the same time. err is the
// first ranker's error, and treatmentErr the second's. The second ranker's
// context is cancelled when the first fails, and its call has always
// returned before this does.
func fetchRankerLists[T, C any](
	ctx context.Context,
	getList func(context.Context, C) ([]T, error),
	control, treatment C,
) (lists [2][]T, treatmentErr, err error) {
	treatmentCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		returned := false
		defer func() {
			if r := recover(); r != nil {
				// The stack is the only pointer to the code that panicked
				treatmentErr = fmt.Errorf("growthbook: interleave GetList panicked: %v\n%s", r, debug.Stack())
			} else if !returned {
				// runtime.Goexit, e.g. from a failed assertion in a test
				treatmentErr = errors.New("growthbook: interleave GetList exited without returning")
			}
		}()
		lists[1], treatmentErr = getList(treatmentCtx, treatment)
		returned = true
	}()
	// Deferred, so the goroutine is also waited for when getList panics here
	returned := false
	defer func() {
		if !returned || err != nil {
			cancel()
		}
		<-done
	}()
	lists[0], err = getList(ctx, control)
	returned = true
	return
}

func (client *Client) reportInterleaveExposure(ctx context.Context, plugins []Plugin, exposure *InterleaveExposure) {
	callback := client.interleaveExposureCallback
	// The event is built before the callback runs and gets its own items when
	// there is one, so that a callback changing or keeping its exposure can't
	// affect what the event consumers get
	var event EventProperties
	if client.hasEventConsumers(plugins) {
		items := exposure.Items
		if callback != nil {
			items = slices.Clone(items)
		}
		event = EventProperties{
			"timestamp":     exposure.Timestamp,
			"experimentId":  exposure.ExperimentID,
			"rankingId":     exposure.RankingID,
			"hashAttribute": exposure.HashAttribute,
			"hashValue":     exposure.HashValue,
			"items":         items,
		}
	} else if callback == nil && client.data.warnedNoInterleaveConsumer.CompareAndSwap(false, true) {
		client.logger.WarnContext(ctx, "Interleave exposures are not being recorded: set WithInterleaveExposureCallback, an event logger or a tracking plugin",
			"experiment", exposure.ExperimentID)
	}
	if callback != nil {
		// Exposure logging must never break serving
		func() {
			defer func() {
				if r := recover(); r != nil {
					client.logger.ErrorContext(ctx, "Interleave exposure callback panicked", "error", r)
				}
			}()
			callback(ctx, exposure, client.extraData)
		}()
	}
	if event != nil {
		client.dispatchEvent(ctx, EventInterleaveExposure, event, client.trackingUserContext())
	}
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

func variationIndex(variations []InterleavingVariation, key string) int {
	for i, v := range variations {
		if v.Key == key {
			return i
		}
	}
	return -1
}

// interleaveHashValue returns a hash attribute's value as the exposure
// records it, and false when the value is missing or falsy, as the JS SDK
// tests it: null, false, 0, NaN and "".
func interleaveHashValue(v value.Value) (string, bool) {
	switch v := v.(type) {
	case nil, value.NullValue:
		return "", false
	case value.BoolValue:
		return v.String(), bool(v)
	case value.NumValue:
		n := float64(v)
		return v.String(), n != 0 && !math.IsNaN(n)
	case value.StrValue:
		return string(v), v != ""
	case value.ObjValue:
		return "[object Object]", true
	}
	return v.String(), true
}

// defaultItemID returns the id function for item types that carry their own
// id, and nil for any other type.
func defaultItemID[T any]() func(*T) string {
	t := reflect.TypeFor[T]()
	if format := scalarID(t.Kind()); format != nil {
		// The common types skip reflection
		switch any((*T)(nil)).(type) {
		case *string:
			return func(item *T) string { return *any(item).(*string) }
		case *int:
			return func(item *T) string { return strconv.Itoa(*any(item).(*int)) }
		}
		return func(item *T) string { return format(reflect.ValueOf(item).Elem()) }
	}

	pointer := t.Kind() == reflect.Pointer
	if pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	field, ok := idField(t)
	if !ok {
		return nil
	}
	format := scalarID(field.Type.Kind())
	return func(item *T) string {
		v := reflect.ValueOf(item).Elem()
		if pointer {
			if v.IsNil() {
				return ""
			}
			v = v.Elem()
		}
		// Errors when the field is promoted through a nil embedded pointer
		id, err := v.FieldByIndexErr(field.Index)
		if err != nil {
			return ""
		}
		return format(id)
	}
}

// scalarID returns how a string or integer value is written as an id, and
// nil for other kinds.
func scalarID(kind reflect.Kind) func(reflect.Value) string {
	switch kind {
	case reflect.String:
		return reflect.Value.String
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return func(v reflect.Value) string { return strconv.FormatInt(v.Int(), 10) }
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return func(v reflect.Value) string { return strconv.FormatUint(v.Uint(), 10) }
	}
	return nil
}

// idField finds a struct's id: the exported string or integer field tagged
// `json:"id"`, or else the one named ID or Id. A struct's own fields come
// before those of the structs it embeds, as they do for encoding/json.
func idField(t reflect.Type) (id reflect.StructField, found bool) {
	// Lower is better: depth first, then a tag over a name
	best := 0
	for _, f := range reflect.VisibleFields(t) {
		if !f.IsExported() || scalarID(f.Type.Kind()) == nil {
			continue
		}
		rank := 2 * len(f.Index)
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "id" {
			if f.Name != "ID" && f.Name != "Id" {
				continue
			}
			rank++
		}
		if !found || rank < best {
			id, best, found = f, rank, true
		}
	}
	return id, found
}

func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}
