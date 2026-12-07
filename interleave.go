package growthbook

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"time"

	"github.com/growthbook/growthbook-golang/internal/value"
)

// EventInterleaveExposure is the event name interleaved impressions are
// dispatched under on the event-logger channel, matching the JS SDK's
// EVENT_INTERLEAVE_EXPOSURE.
const EventInterleaveExposure = "Interleave Exposure"

// interleaveFeaturePrefix prefixes an interleaving's key to give the id of
// the feature that carries its targeting.
const interleaveFeaturePrefix = "$interleave:"

// ErrInterleaveItemID is returned by [Interleave] when GetItemID is not set
// and the item type has no default id.
var ErrInterleaveItemID = errors.New("growthbook: interleave needs GetItemID for items that are not strings or integers")

// InterleavingVariation is one ranker of an interleaving as the payload
// carries it. Config is the ranker's JSON config, authored in GrowthBook.
type InterleavingVariation struct {
	Key    string          `json:"key"`
	Config json.RawMessage `json:"config"`
}

// InterleavingDefinition is an interleaving experiment in the SDK payload.
// Its targeting is not here: it is the rule of the feature
// "$interleave:<key>".
type InterleavingDefinition struct {
	// TrackingKey is the experiment id exposures are recorded under
	TrackingKey   string `json:"trackingKey"`
	HashAttribute string `json:"hashAttribute"`
	Seed          string `json:"seed"`
	// Variations are the rankers, control first. Interleaving needs two.
	Variations []InterleavingVariation `json:"variations"`
}

// InterleavingDefinitions maps interleaving keys to their definitions.
type InterleavingDefinitions map[string]InterleavingDefinition

// UnmarshalJSON decodes leniently, so a definition this SDK cannot parse
// doesn't block the feature update it arrived with. Such a definition is
// left out, and [Interleave] serves its fallback config. A section that is
// not an object, null included, decodes to no definitions.
func (defs *InterleavingDefinitions) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(data, &raw)
	out := make(InterleavingDefinitions, len(raw))
	for key, rawDef := range raw {
		var def InterleavingDefinition
		if json.Unmarshal(rawDef, &def) == nil {
			out[key] = def
		}
	}
	*defs = out
	return nil
}

// InterleaveRanker is one ranker of an interleaving, with its config decoded
// into C.
type InterleaveRanker[C any] struct {
	Key    string
	Config C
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
	// for both rankers at the same time, the second on its own goroutine.
	GetList func(ctx context.Context, config C) ([]T, error)
	// FallbackConfig is used when the interleaving isn't in the payload
	FallbackConfig C
	// RankingID identifies one query or impression. It seeds the draft, so
	// reusing it, e.g. across pages, replays the same list. Defaults to a
	// random UUID.
	RankingID string
	// Disabled skips interleaving for this call, e.g. for a sort the user
	// selected, and serves the first ranker's list.
	Disabled bool
	// GetItemID returns an item's id, which must not be empty. It is called
	// once per item. It can be left nil when T is a string or integer type,
	// which are their own ids.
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

// InterleaveResult is the outcome of an [Interleave] call.
type InterleaveResult[T any] struct {
	// Result is the list to show, in order. Don't re-sort or filter it.
	Result []T
	// InExperiment is true when Result was interleaved from both rankers
	InExperiment bool
	// Variation is the key of the ranker whose list was served when it was
	// not interleaved. Empty when interleaved, or when the fallback config
	// was used.
	Variation     string
	RankingID     string
	TrackingProps InterleaveTrackingProps
}

// Interleave merges the lists of an interleaving experiment's two rankers
// into one with team-draft interleaving, and reports the impression to the
// exposure callback and the event logger. The same payload and RankingID
// always give the same order.
//
// The list is not interleaved, and nothing is reported, when the experiment
// is not in the payload, its targeting excludes the user, the user has no
// hash attribute, the client is disabled or in QA mode, the second ranker
// fails or an item has no id. Then the first ranker's list is served, or the
// fallback config's when the experiment is not in the payload.
//
// It returns an error when the list it has to serve cannot be fetched, i.e.
// when GetList fails for the first ranker or the fallback config, and when
// the options are invalid.
//
// Interleave is safe for concurrent use.
func Interleave[T, C any](ctx context.Context, client *Client, opts InterleaveOptions[T, C]) (*InterleaveResult[T], error) {
	if opts.GetList == nil {
		return nil, errors.New("growthbook: interleave needs GetList")
	}
	getItemID := opts.GetItemID
	if getItemID == nil {
		if getItemID = defaultItemID[T](); getItemID == nil {
			return nil, ErrInterleaveItemID
		}
	}
	rankingID := opts.RankingID
	if rankingID == "" {
		var err error
		if rankingID, err = newUUID(); err != nil {
			return nil, err
		}
	}

	// One snapshot of the definitions and the features, so a payload update
	// during the call can't pair a definition with another payload's flag
	e, plugins := client.evaluator(ctx)
	def := e.interleavings[opts.Key]
	variations := def.Variations

	capItems := func(items []T) []T {
		if opts.MaxItems > 0 && len(items) > opts.MaxItems {
			return items[:opts.MaxItems]
		}
		return items
	}
	notInterleaved := func(variation string, items []T) *InterleaveResult[T] {
		return &InterleaveResult[T]{Result: capItems(items), Variation: variation, RankingID: rankingID}
	}
	// Serves one ranker's list, or the fallback config's for index -1
	serve := func(index int) (*InterleaveResult[T], error) {
		config, variation := opts.FallbackConfig, ""
		if index >= 0 {
			decoded, err := decodeRankerConfig[C](variations[index].Config)
			if err != nil {
				client.logger.ErrorContext(ctx, "Interleave ranker config doesn't fit the config type, serving the fallback config",
					"key", opts.Key, "ranker", variations[index].Key, "error", err)
			} else {
				config, variation = decoded, variations[index].Key
			}
		}
		items, err := opts.GetList(ctx, config)
		if err != nil {
			return nil, err
		}
		return notInterleaved(variation, items), nil
	}
	first := -1
	if len(variations) > 0 {
		first = 0
	}

	// QA mode and a disabled client stop experiments, but not the forced rule
	// the flag serves interleaving with
	if opts.Disabled || !client.enabled || client.qaMode {
		return serve(first)
	}
	if len(variations) != 2 {
		return serve(-1)
	}

	res := e.evalFeature(interleaveFeaturePrefix + opts.Key)
	client.fireTracking(ctx, &e, plugins)
	if flag, ok := res.Value.(map[string]any); !ok || !truthy(flag["interleave"]) {
		// A flag that isn't interleaving serves its value, a ranker's key
		if key, ok := res.Value.(string); ok {
			return serve(variationIndex(variations, key))
		}
		return serve(0)
	}

	hashValue, ok := interleaveHashValue(client.attributes[def.HashAttribute])
	if !ok {
		return serve(0)
	}

	control, err := decodeRankerConfig[C](variations[0].Config)
	if err != nil {
		return serve(0)
	}
	treatment, err := decodeRankerConfig[C](variations[1].Config)
	if err != nil {
		client.logger.ErrorContext(ctx, "Interleave ranker config doesn't fit the config type, serving the first ranker",
			"key", opts.Key, "ranker", variations[1].Key, "error", err)
		return serve(0)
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
		return notInterleaved(variations[0].Key, lists[0]), nil
	}

	var ids [2][]string
	for ranker, items := range lists {
		ids[ranker] = make([]string, len(items))
		for i, item := range items {
			id := getItemID(item)
			if id == "" {
				client.logger.ErrorContext(ctx, "Interleave needs an id for every item, serving the first ranker", "key", opts.Key)
				return notInterleaved(variations[0].Key, lists[0]), nil
			}
			ids[ranker][i] = id
		}
	}

	// One hash per round, split at the midpoint: an even coin flip
	seedValue := rankingID + ":"
	picks := teamDraft(ids, func(round int) int {
		if *hash(def.Seed, seedValue+strconv.Itoa(round), 2) < 0.5 {
			return 0
		}
		return 1
	}, opts.MaxItems)

	items := make([]T, len(picks))
	meta := make([]InterleavedItem, len(picks))
	for position, pick := range picks {
		items[position] = lists[pick.ranker][pick.index]
		meta[position] = InterleavedItem{
			ItemID:      ids[pick.ranker][pick.index],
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

// teamDraft merges two rankers' lists, given as item ids. Each round both
// rankers pick their highest item that isn't placed yet, in the order
// firstPicker gives for the round: 0 when the first ranker picks first.
// maxItems caps the result when positive.
func teamDraft(ids [2][]string, firstPicker func(round int) int, maxItems int) []draftPick {
	size := len(ids[0]) + len(ids[1])
	if maxItems > 0 && maxItems < size {
		size = maxItems
	}
	picks := make([]draftPick, 0, size)
	taken := make(map[string]struct{}, size)
	var cursors [2]int

	// The index of the ranker's highest item that isn't placed, or -1. A
	// cursor only moves forward, so the draft reads each list once.
	next := func(ranker int) int {
		list, c := ids[ranker], cursors[ranker]
		for c < len(list) {
			if _, ok := taken[list[c]]; !ok {
				break
			}
			c++
		}
		cursors[ranker] = c
		if c == len(list) {
			return -1
		}
		return c
	}
	place := func(ranker, index int, competitive bool) {
		taken[ids[ranker][index]] = struct{}{}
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
		if ids[0][a] == ids[1][b] {
			if capped(1) {
				return picks
			}
			place(first, firstIndex, false)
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
		defer func() {
			if r := recover(); r != nil {
				treatmentErr = fmt.Errorf("growthbook: interleave GetList panicked: %v", r)
			}
		}()
		lists[1], treatmentErr = getList(treatmentCtx, treatment)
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
	if client.interleaveExposureCallback != nil {
		// Exposure logging must never break serving
		func() {
			defer func() {
				if r := recover(); r != nil {
					client.logger.ErrorContext(ctx, "Interleave exposure callback panicked", "error", r)
				}
			}()
			client.interleaveExposureCallback(ctx, exposure, client.extraData)
		}()
	}
	if client.hasEventConsumers(plugins) {
		client.dispatchEvent(ctx, EventInterleaveExposure, EventProperties{
			"timestamp":     exposure.Timestamp,
			"experimentId":  exposure.ExperimentID,
			"rankingId":     exposure.RankingID,
			"hashAttribute": exposure.HashAttribute,
			"hashValue":     exposure.HashValue,
			"items":         exposure.Items,
		}, client.trackingUserContext())
	}
}

// GetInterleaveRankers returns the rankers of every interleaving in the
// client's payload, control first, keyed by interleaving key. It ignores
// targeting, so a job with no user can pre-compute each ranker's lists. An
// interleaving whose config doesn't decode into C is an error.
func GetInterleaveRankers[C any](client *Client) (map[string][]InterleaveRanker[C], error) {
	active := client.data.activeInterleavings()
	out := make(map[string][]InterleaveRanker[C], len(active))
	for key, def := range active {
		rankers, err := interleaveRankers[C](key, def)
		if err != nil {
			return nil, err
		}
		out[key] = rankers
	}
	return out, nil
}

// GetInterleaveRankersForKey returns the rankers of one interleaving, control
// first, or nil when it is not in the client's payload. See
// [GetInterleaveRankers].
func GetInterleaveRankersForKey[C any](client *Client, key string) ([]InterleaveRanker[C], error) {
	def, ok := client.data.activeInterleavings()[key]
	if !ok {
		return nil, nil
	}
	return interleaveRankers[C](key, def)
}

func interleaveRankers[C any](key string, def InterleavingDefinition) ([]InterleaveRanker[C], error) {
	rankers := make([]InterleaveRanker[C], len(def.Variations))
	for i, v := range def.Variations {
		config, err := decodeRankerConfig[C](v.Config)
		if err != nil {
			return nil, fmt.Errorf("growthbook: config of ranker %q of interleaving %q: %w", v.Key, key, err)
		}
		rankers[i] = InterleaveRanker[C]{Key: v.Key, Config: config}
	}
	return rankers, nil
}

// activeInterleavings returns the definitions [Interleave] can draft: those
// with two rankers whose flag is in the payload. One that outlived its flag
// would only ever serve the first ranker.
func (d *data) activeInterleavings() InterleavingDefinitions {
	d.mu.RLock()
	defer d.mu.RUnlock()
	active := make(InterleavingDefinitions, len(d.interleavings))
	for key, def := range d.interleavings {
		if _, ok := d.features[interleaveFeaturePrefix+key]; ok && len(def.Variations) == 2 {
			active[key] = def
		}
	}
	return active
}

// decodeRankerConfig decodes a ranker's JSON config into a new C, so no call
// shares a config with another.
func decodeRankerConfig[C any](raw json.RawMessage) (C, error) {
	var config C
	if len(raw) == 0 {
		return config, nil
	}
	err := json.Unmarshal(raw, &config)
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

// defaultItemID returns the id function for item types that are their own
// id, strings and integers, and nil for any other type.
func defaultItemID[T any]() func(T) string {
	switch reflect.TypeFor[T]().Kind() {
	case reflect.String:
		return func(item T) string {
			if s, ok := any(item).(string); ok {
				return s
			}
			return reflect.ValueOf(item).String()
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return func(item T) string {
			if n, ok := any(item).(int); ok {
				return strconv.Itoa(n)
			}
			return strconv.FormatInt(reflect.ValueOf(item).Int(), 10)
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return func(item T) string {
			return strconv.FormatUint(reflect.ValueOf(item).Uint(), 10)
		}
	}
	return nil
}

// newUUID returns a random version 4 UUID.
func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}
