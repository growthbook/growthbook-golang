package growthbook

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

// caseItemID is the item id function the conformance cases are written for:
// a string or number is its own id, any other item has its id in "id".
func caseItemID(item any) string {
	switch v := item.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case map[string]any:
		if _, isObject := v["id"].(map[string]any); v["id"] == nil || isObject {
			return ""
		}
		return caseItemID(v["id"])
	}
	return ""
}

type teamDraftCase struct {
	Name         string
	A, B         []any
	FirstPickers []int
	MaxItems     int
	Expected     struct {
		Items []any             `json:"items"`
		Meta  []InterleavedItem `json:"meta"`
	}
}

func (c teamDraftCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		lists := [2][]any{c.A, c.B}
		var ids [2][]string
		for ranker, list := range lists {
			for _, item := range list {
				ids[ranker] = append(ids[ranker], caseItemID(item))
			}
		}
		picks := teamDraft(ids, func(round int) int {
			return c.FirstPickers[round%len(c.FirstPickers)]
		}, c.MaxItems)

		items := []any{}
		meta := []InterleavedItem{}
		for position, pick := range picks {
			items = append(items, lists[pick.ranker][pick.index])
			meta = append(meta, InterleavedItem{
				ItemID:      ids[pick.ranker][pick.index],
				Variation:   []string{"A", "B"}[pick.ranker],
				Position:    position,
				Competitive: pick.competitive,
			})
		}
		require.Equal(t, c.Expected.Items, items)
		require.Equal(t, c.Expected.Meta, meta)
	})
}

// caseRankerConfig is the ranker config of the conformance cases: the name
// of the list the ranker returns.
type caseRankerConfig struct {
	List string `json:"list"`
}

type interleaveCase struct {
	Name string
	Env  struct {
		Payload    json.RawMessage `json:"payload"`
		Attributes Attributes      `json:"attributes"`
		Enabled    *bool           `json:"enabled"`
		QaMode     *bool           `json:"qaMode"`
	}
	Opts struct {
		Key            string           `json:"key"`
		RankingID      string           `json:"rankingId"`
		MaxItems       int              `json:"maxItems"`
		Enabled        *bool            `json:"enabled"`
		FallbackConfig caseRankerConfig `json:"fallbackConfig"`
		Lists          map[string][]any `json:"lists"`
	}
	Expected struct {
		Error         bool                    `json:"error"`
		Result        []any                   `json:"result"`
		InExperiment  bool                    `json:"inExperiment"`
		Variation     string                  `json:"variation"`
		TrackingProps InterleaveTrackingProps `json:"trackingProps"`
		Exposure      *InterleaveExposure     `json:"exposure"`
	}
}

func (c interleaveCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		var exposures []*InterleaveExposure
		opts := []ClientOption{
			WithAttributes(c.Env.Attributes),
			WithInterleaveExposureCallback(func(_ context.Context, e *InterleaveExposure, _ any) {
				exposures = append(exposures, e)
			}),
			withSilentTestLogger(),
		}
		if c.Env.Enabled != nil {
			opts = append(opts, WithEnabled(*c.Env.Enabled))
		}
		if c.Env.QaMode != nil {
			opts = append(opts, WithQaMode(*c.Env.QaMode))
		}
		client, err := NewClient(context.Background(), opts...)
		require.NoError(t, err)
		require.NoError(t, client.UpdateFromApiResponseJSON(string(c.Env.Payload)))

		res, err := Interleave(context.Background(), client, InterleaveOptions[any, caseRankerConfig]{
			Key:            c.Opts.Key,
			RankingID:      c.Opts.RankingID,
			MaxItems:       c.Opts.MaxItems,
			Disabled:       c.Opts.Enabled != nil && !*c.Opts.Enabled,
			FallbackConfig: c.Opts.FallbackConfig,
			GetItemID:      caseItemID,
			GetList: func(_ context.Context, config caseRankerConfig) ([]any, error) {
				list, ok := c.Opts.Lists[config.List]
				if !ok {
					return nil, fmt.Errorf("no list %q", config.List)
				}
				return list, nil
			},
		})
		if c.Expected.Error {
			require.Error(t, err)
			require.Empty(t, exposures)
			return
		}
		require.NoError(t, err)
		require.Equal(t, c.Expected.Result, res.Result)
		require.Equal(t, c.Expected.InExperiment, res.InExperiment)
		require.Equal(t, c.Expected.Variation, res.Variation)
		require.Equal(t, c.Expected.TrackingProps, res.TrackingProps)
		require.Equal(t, c.Opts.RankingID, res.RankingID)
		if c.Expected.Exposure == nil {
			require.Empty(t, exposures)
			return
		}
		require.Len(t, exposures, 1)
		require.Positive(t, exposures[0].Timestamp)
		exposures[0].Timestamp = 0
		require.Equal(t, c.Expected.Exposure, exposures[0])
	})
}

const testInterleavePayload = `{
	"features": {
		"$interleave:search": {
			"defaultValue": "popular",
			"rules": [{
				"id": "$interleave:search",
				"force": {"interleave": true},
				"coverage": 1,
				"hashAttribute": "id",
				"seed": "search-seed",
				"hashVersion": 2
			}]
		}
	},
	"interleavings": {
		"search": {
			"trackingKey": "search-tk",
			"hashAttribute": "id",
			"seed": "search-seed",
			"variations": [
				{"key": "popular", "config": {"list": "popular"}},
				{"key": "buyers-pick", "config": {"list": "buyers"}}
			]
		}
	}
}`

var testInterleaveLists = map[string][]string{
	"popular":  {"a", "b", "c", "d", "e"},
	"buyers":   {"a", "x", "c", "y", "z"},
	"fallback": {"f1", "f2", "f3"},
}

func testInterleaveClient(t testing.TB, payload string, opts ...ClientOption) *Client {
	t.Helper()
	opts = append([]ClientOption{WithAttributes(Attributes{"id": "u1"}), withSilentTestLogger()}, opts...)
	client, err := NewClient(context.Background(), opts...)
	require.NoError(t, err)
	require.NoError(t, client.UpdateFromApiResponseJSON(payload))
	return client
}

func testInterleaveOptions() InterleaveOptions[string, caseRankerConfig] {
	return InterleaveOptions[string, caseRankerConfig]{
		Key:            "search",
		RankingID:      "r1",
		FallbackConfig: caseRankerConfig{List: "fallback"},
		GetList: func(_ context.Context, config caseRankerConfig) ([]string, error) {
			list, ok := testInterleaveLists[config.List]
			if !ok {
				return nil, fmt.Errorf("no list %q", config.List)
			}
			return list, nil
		},
	}
}

func TestInterleaveDefaults(t *testing.T) {
	ctx := context.Background()
	client := testInterleaveClient(t, testInterleavePayload)

	t.Run("string items need no GetItemID", func(t *testing.T) {
		res, err := Interleave(ctx, client, testInterleaveOptions())
		require.NoError(t, err)
		require.True(t, res.InExperiment)
		require.Equal(t, []string{"a", "b", "x", "c", "d", "y", "e", "z"}, res.Result)
	})

	t.Run("named string and integer items need no GetItemID", func(t *testing.T) {
		type sku string
		res, err := Interleave(ctx, client, InterleaveOptions[sku, caseRankerConfig]{
			Key: "search", RankingID: "r1",
			GetList: func(_ context.Context, config caseRankerConfig) ([]sku, error) {
				if config.List == "popular" {
					return []sku{"a", "b"}, nil
				}
				return []sku{"c", "a"}, nil
			},
		})
		require.NoError(t, err)
		require.True(t, res.InExperiment)
		require.Equal(t, []sku{"a", "c", "b"}, res.Result)

		var exposure *InterleaveExposure
		child, err := client.WithInterleaveExposureCallback(func(_ context.Context, e *InterleaveExposure, _ any) { exposure = e })
		require.NoError(t, err)
		ints, err := Interleave(ctx, child, InterleaveOptions[int64, caseRankerConfig]{
			Key: "search", RankingID: "r1",
			GetList: func(_ context.Context, config caseRankerConfig) ([]int64, error) {
				if config.List == "popular" {
					return []int64{1, 2}, nil
				}
				return []int64{-3, 1}, nil
			},
		})
		require.NoError(t, err)
		require.Equal(t, []int64{1, -3, 2}, ints.Result)
		require.Equal(t, "-3", exposure.Items[1].ItemID)
	})

	t.Run("struct items without GetItemID are an error, interleaved or not", func(t *testing.T) {
		type product struct{ SKU string }
		for _, disabled := range []bool{false, true} {
			called := false
			_, err := Interleave(ctx, client, InterleaveOptions[product, caseRankerConfig]{
				Key: "search", Disabled: disabled,
				GetList: func(context.Context, caseRankerConfig) ([]product, error) {
					called = true
					return nil, nil
				},
			})
			require.ErrorIs(t, err, ErrInterleaveItemID)
			require.False(t, called)
		}
	})

	t.Run("GetList is required", func(t *testing.T) {
		_, err := Interleave(ctx, client, InterleaveOptions[string, caseRankerConfig]{Key: "search"})
		require.Error(t, err)
	})

	t.Run("GetItemID is called once per item", func(t *testing.T) {
		calls := map[string]int{}
		var mu sync.Mutex
		opts := testInterleaveOptions()
		opts.GetItemID = func(item string) string {
			mu.Lock()
			defer mu.Unlock()
			calls[item]++
			return item
		}
		_, err := Interleave(ctx, client, opts)
		require.NoError(t, err)
		// "a" and "c" are in both lists
		require.Equal(t, map[string]int{"a": 2, "b": 1, "c": 2, "d": 1, "e": 1, "x": 1, "y": 1, "z": 1}, calls)
	})

	t.Run("the ranking id defaults to a new UUID", func(t *testing.T) {
		opts := testInterleaveOptions()
		opts.RankingID = ""
		first, err := Interleave(ctx, client, opts)
		require.NoError(t, err)
		second, err := Interleave(ctx, client, opts)
		require.NoError(t, err)
		require.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, first.RankingID)
		require.NotEqual(t, first.RankingID, second.RankingID)
		require.Equal(t, first.RankingID, first.TrackingProps.RankingID)
	})

	t.Run("the result doesn't share the rankers' lists", func(t *testing.T) {
		res, err := Interleave(ctx, client, testInterleaveOptions())
		require.NoError(t, err)
		res.Result[0] = "changed"
		require.Equal(t, "a", testInterleaveLists["popular"][0])
	})
}

func TestInterleaveRankerConfig(t *testing.T) {
	ctx := context.Background()
	payload := func(control, treatment string) string {
		return `{"features": {"$interleave:search": {"defaultValue": "popular", "rules": [{"force": {"interleave": true}}]}},
			"interleavings": {"search": {"trackingKey": "tk", "hashAttribute": "id", "seed": "s", "variations": [
				{"key": "popular", "config": ` + control + `}, {"key": "buyers-pick", "config": ` + treatment + `}]}}}`
	}

	t.Run("each call gets its own decoded config", func(t *testing.T) {
		type config struct {
			List  string   `json:"list"`
			Boost []string `json:"boost"`
		}
		client := testInterleaveClient(t, payload(`{"list": "popular", "boost": ["a"]}`, `{"list": "buyers", "boost": ["b"]}`))
		opts := InterleaveOptions[string, config]{
			Key: "search",
			GetList: func(_ context.Context, c config) ([]string, error) {
				boost := c.Boost[0]
				c.Boost[0] = "changed"
				return []string{boost}, nil
			},
		}
		for i := 0; i < 2; i++ {
			res, err := Interleave(ctx, client, opts)
			require.NoError(t, err)
			require.ElementsMatch(t, []string{"a", "b"}, res.Result)
		}
	})

	t.Run("a first ranker's config of the wrong type serves the fallback config", func(t *testing.T) {
		client := testInterleaveClient(t, payload(`{"list": 1}`, `{"list": "buyers"}`))
		for _, disabled := range []bool{false, true} {
			opts := testInterleaveOptions()
			opts.Disabled = disabled
			res, err := Interleave(ctx, client, opts)
			require.NoError(t, err)
			require.False(t, res.InExperiment)
			require.Empty(t, res.Variation)
			require.Equal(t, testInterleaveLists["fallback"], res.Result)
		}
	})

	t.Run("a second ranker's config of the wrong type serves the first ranker", func(t *testing.T) {
		client := testInterleaveClient(t, payload(`{"list": "popular"}`, `"buyers"`))
		res, err := Interleave(ctx, client, testInterleaveOptions())
		require.NoError(t, err)
		require.False(t, res.InExperiment)
		require.Equal(t, "popular", res.Variation)
		require.Equal(t, testInterleaveLists["popular"], res.Result)
	})

	t.Run("a missing config is the zero config", func(t *testing.T) {
		client := testInterleaveClient(t, `{"features": {"$interleave:search": {"defaultValue": {"interleave": true}}},
			"interleavings": {"search": {"hashAttribute": "id", "variations": [{"key": "a"}, {"key": "b", "config": null}]}}}`)
		var configs []caseRankerConfig
		var mu sync.Mutex
		res, err := Interleave(ctx, client, InterleaveOptions[string, caseRankerConfig]{
			Key: "search",
			GetList: func(_ context.Context, config caseRankerConfig) ([]string, error) {
				mu.Lock()
				defer mu.Unlock()
				configs = append(configs, config)
				return []string{"x"}, nil
			},
		})
		require.NoError(t, err)
		require.True(t, res.InExperiment)
		require.Equal(t, []caseRankerConfig{{}, {}}, configs)
	})
}

func TestInterleaveGetListFailures(t *testing.T) {
	ctx := context.Background()
	client := testInterleaveClient(t, testInterleavePayload)

	t.Run("a panic in the second ranker serves the first", func(t *testing.T) {
		opts := testInterleaveOptions()
		opts.GetList = func(_ context.Context, config caseRankerConfig) ([]string, error) {
			if config.List == "buyers" {
				panic("boom")
			}
			return testInterleaveLists[config.List], nil
		}
		res, err := Interleave(ctx, client, opts)
		require.NoError(t, err)
		require.False(t, res.InExperiment)
		require.Equal(t, "popular", res.Variation)
		require.Equal(t, testInterleaveLists["popular"], res.Result)
	})

	t.Run("the first ranker's error cancels the second and waits for it", func(t *testing.T) {
		failure := errors.New("ranker down")
		var secondDone atomic.Bool
		opts := testInterleaveOptions()
		opts.GetList = func(ctx context.Context, config caseRankerConfig) ([]string, error) {
			if config.List == "popular" {
				return nil, failure
			}
			<-ctx.Done()
			secondDone.Store(true)
			return nil, ctx.Err()
		}
		_, err := Interleave(ctx, client, opts)
		require.ErrorIs(t, err, failure)
		require.True(t, secondDone.Load())
	})

	t.Run("a panic in the first ranker cancels the second and waits for it", func(t *testing.T) {
		var secondDone atomic.Bool
		opts := testInterleaveOptions()
		opts.GetList = func(ctx context.Context, config caseRankerConfig) ([]string, error) {
			if config.List == "popular" {
				panic("boom")
			}
			<-ctx.Done()
			secondDone.Store(true)
			return nil, ctx.Err()
		}
		require.PanicsWithValue(t, "boom", func() { _, _ = Interleave(ctx, client, opts) })
		require.True(t, secondDone.Load())
	})

	t.Run("both rankers run at the same time", func(t *testing.T) {
		started := make(chan struct{}, 2)
		release := make(chan struct{})
		opts := testInterleaveOptions()
		opts.GetList = func(_ context.Context, config caseRankerConfig) ([]string, error) {
			started <- struct{}{}
			<-release
			return testInterleaveLists[config.List], nil
		}
		done := make(chan error, 1)
		go func() {
			_, err := Interleave(ctx, client, opts)
			done <- err
		}()
		// Both calls start before either returns
		<-started
		<-started
		close(release)
		require.NoError(t, <-done)
	})
}

func TestInterleaveExposure(t *testing.T) {
	ctx := context.Background()

	t.Run("a panicking callback doesn't break serving", func(t *testing.T) {
		client := testInterleaveClient(t, testInterleavePayload,
			WithInterleaveExposureCallback(func(context.Context, *InterleaveExposure, any) { panic("boom") }))
		res, err := Interleave(ctx, client, testInterleaveOptions())
		require.NoError(t, err)
		require.True(t, res.InExperiment)
	})

	t.Run("the callback gets the client's extra data", func(t *testing.T) {
		var got any
		client := testInterleaveClient(t, testInterleavePayload, WithExtraData("extra"),
			WithInterleaveExposureCallback(func(_ context.Context, _ *InterleaveExposure, extra any) { got = extra }))
		_, err := Interleave(ctx, client, testInterleaveOptions())
		require.NoError(t, err)
		require.Equal(t, "extra", got)
	})

	t.Run("the event logger gets the exposure and the flag's evaluation", func(t *testing.T) {
		type event struct {
			name  string
			props EventProperties
			user  *EventUserContext
		}
		var events []event
		client := testInterleaveClient(t, testInterleavePayload,
			WithEventLogger(func(_ context.Context, name string, props EventProperties, user *EventUserContext) {
				events = append(events, event{name, props, user})
			}))
		_, err := Interleave(ctx, client, testInterleaveOptions())
		require.NoError(t, err)
		require.Len(t, events, 2)
		require.Equal(t, EventFeatureEvaluated, events[0].name)
		require.Equal(t, "$interleave:search", events[0].props["feature"])

		exposure := events[1]
		require.Equal(t, EventInterleaveExposure, exposure.name)
		require.Equal(t, Attributes{"id": "u1"}, exposure.user.Attributes)
		require.Positive(t, exposure.props["timestamp"])
		delete(exposure.props, "timestamp")
		items := exposure.props["items"].([]InterleavedItem)
		require.Len(t, items, 8)
		require.Equal(t, InterleavedItem{ItemID: "b", Variation: "popular", Position: 1, Competitive: true}, items[1])
		delete(exposure.props, "items")
		require.Equal(t, EventProperties{
			"experimentId":  "search-tk",
			"rankingId":     "r1",
			"hashAttribute": "id",
			"hashValue":     "u1",
		}, exposure.props)

		// The properties serialize with the names the exposure query reads
		data, err := json.Marshal(items[1])
		require.NoError(t, err)
		require.JSONEq(t, `{"itemId": "b", "variation": "popular", "position": 1, "competitive": true}`, string(data))
	})

	t.Run("nothing is logged without a consumer", func(t *testing.T) {
		// LogEvent warns when nothing consumes it, which would repeat per impression
		var logs bytes.Buffer
		client := testInterleaveClient(t, testInterleavePayload, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
		res, err := Interleave(ctx, client, testInterleaveOptions())
		require.NoError(t, err)
		require.True(t, res.InExperiment)
		require.Empty(t, logs.String())
	})

	t.Run("an object hash attribute is recorded as JS would", func(t *testing.T) {
		var exposure *InterleaveExposure
		client := testInterleaveClient(t, `{"features": {"$interleave:search": {"defaultValue": {"interleave": true}}},
			"interleavings": {"search": {"hashAttribute": "id", "variations": [{"key": "a"}, {"key": "b"}]}}}`,
			WithAttributes(Attributes{"id": map[string]any{"a": 1}}),
			WithInterleaveExposureCallback(func(_ context.Context, e *InterleaveExposure, _ any) { exposure = e }))
		opts := testInterleaveOptions()
		opts.GetList = func(context.Context, caseRankerConfig) ([]string, error) { return []string{"x"}, nil }
		_, err := Interleave(ctx, client, opts)
		require.NoError(t, err)
		require.Equal(t, "[object Object]", exposure.HashValue)
	})
}

func TestInterleavePayload(t *testing.T) {
	ctx := context.Background()
	inExperiment := func(t *testing.T, client *Client) bool {
		res, err := Interleave(ctx, client, testInterleaveOptions())
		require.NoError(t, err)
		return res.InExperiment
	}
	variation := func(t *testing.T, client *Client) string {
		res, err := Interleave(ctx, client, testInterleaveOptions())
		require.NoError(t, err)
		return res.Variation
	}

	t.Run("encrypted interleavings are decrypted", func(t *testing.T) {
		key := bytes.Repeat([]byte{3}, 16)
		var payload map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(testInterleavePayload), &payload))
		interleavings := string(payload["interleavings"])
		delete(payload, "interleavings")
		payload["encryptedInterleavings"], _ = json.Marshal(encryptJSON(t, key, interleavings))
		data, err := json.Marshal(payload)
		require.NoError(t, err)

		client := testInterleaveClient(t, string(data), WithDecryptionKey(base64.StdEncoding.EncodeToString(key)))
		require.True(t, inExperiment(t, client))

		reduced, err := client.ReducePayload(ReducePayloadOptions{})
		require.NoError(t, err)
		var out map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(reduced, &out))
		require.JSONEq(t, interleavings, string(out["interleavings"]))
		require.NotContains(t, out, "encryptedInterleavings")
	})

	t.Run("interleavings that fail to decrypt keep the previous ones", func(t *testing.T) {
		client := testInterleaveClient(t, testInterleavePayload, WithDecryptionKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 16))))
		require.NoError(t, client.UpdateFromApiResponseJSON(`{"encryptedInterleavings": "not encrypted"}`))
		require.True(t, inExperiment(t, client))
	})

	t.Run("an update with only interleavings keeps the features", func(t *testing.T) {
		client := testInterleaveClient(t, `{"features": {"$interleave:search": {"defaultValue": {"interleave": true}}}}`)
		require.False(t, inExperiment(t, client))
		require.NoError(t, client.UpdateFromApiResponseJSON(`{"interleavings": {"search": {"trackingKey": "tk", "hashAttribute": "id", "seed": "s",
			"variations": [{"key": "popular", "config": {"list": "popular"}}, {"key": "buyers-pick", "config": {"list": "buyers"}}]}}}`))
		require.True(t, inExperiment(t, client))
	})

	t.Run("an update without features keeps the interleavings", func(t *testing.T) {
		client := testInterleaveClient(t, testInterleavePayload)
		require.NoError(t, client.UpdateFromApiResponseJSON(`{"savedGroups": {}}`))
		require.True(t, inExperiment(t, client))
	})

	t.Run("a features update without interleavings drops them", func(t *testing.T) {
		// The API leaves the section out once no interleaving runs
		client := testInterleaveClient(t, testInterleavePayload)
		require.NoError(t, client.UpdateFromApiResponseJSON(`{"features": {"f": {"defaultValue": 1}}}`))
		require.False(t, inExperiment(t, client))
		require.Empty(t, variation(t, client))

		reduced, err := client.ReducePayload(ReducePayloadOptions{})
		require.NoError(t, err)
		require.NotContains(t, string(reduced), "interleavings")
	})

	t.Run("empty and null interleavings clear them", func(t *testing.T) {
		for _, section := range []string{`{}`, `null`, `[]`} {
			client := testInterleaveClient(t, testInterleavePayload)
			require.NoError(t, client.UpdateFromApiResponseJSON(`{"interleavings": `+section+`}`))
			require.False(t, inExperiment(t, client))
			require.Empty(t, variation(t, client), section)
		}
	})

	t.Run("a malformed definition is left out and doesn't block the update", func(t *testing.T) {
		client := testInterleaveClient(t, `{"features": {"$interleave:search": {"defaultValue": {"interleave": true}}, "$interleave:bad": {"defaultValue": {"interleave": true}}},
			"interleavings": {"bad": {"variations": "nope"}, "worse": 1, "search": {"hashAttribute": "id", "variations": [
				{"key": "popular", "config": {"list": "popular"}}, {"key": "buyers-pick", "config": {"list": "buyers"}}]}}}`)
		require.True(t, inExperiment(t, client))
		opts := testInterleaveOptions()
		opts.Key = "bad"
		res, err := Interleave(ctx, client, opts)
		require.NoError(t, err)
		require.Equal(t, testInterleaveLists["fallback"], res.Result)
	})
}

func TestGetInterleaveRankers(t *testing.T) {
	client := testInterleaveClient(t, `{
		"features": {"$interleave:search": {"defaultValue": "popular"}, "$interleave:one": {"defaultValue": "a"}},
		"interleavings": {
			"search": {"variations": [{"key": "popular", "config": {"list": "popular"}}, {"key": "buyers-pick", "config": {"list": "buyers"}}]},
			"one": {"variations": [{"key": "a", "config": {"list": "a"}}]},
			"no-flag": {"variations": [{"key": "a", "config": {"list": "a"}}, {"key": "b", "config": {"list": "b"}}]}
		}
	}`, WithAttributes(Attributes{}))
	search := []InterleaveRanker[caseRankerConfig]{
		{Key: "popular", Config: caseRankerConfig{List: "popular"}},
		{Key: "buyers-pick", Config: caseRankerConfig{List: "buyers"}},
	}

	t.Run("returns the interleavings with two rankers and a flag, ignoring targeting", func(t *testing.T) {
		all, err := GetInterleaveRankers[caseRankerConfig](client)
		require.NoError(t, err)
		require.Equal(t, map[string][]InterleaveRanker[caseRankerConfig]{"search": search}, all)
	})

	t.Run("returns one interleaving's rankers", func(t *testing.T) {
		rankers, err := GetInterleaveRankersForKey[caseRankerConfig](client, "search")
		require.NoError(t, err)
		require.Equal(t, search, rankers)
		for _, key := range []string{"one", "no-flag", "unknown"} {
			rankers, err := GetInterleaveRankersForKey[caseRankerConfig](client, key)
			require.NoError(t, err)
			require.Nil(t, rankers, key)
		}
	})

	t.Run("a config of the wrong type is an error", func(t *testing.T) {
		_, err := GetInterleaveRankers[[]string](client)
		require.ErrorContains(t, err, `"search"`)
		_, err = GetInterleaveRankersForKey[int](client, "search")
		require.Error(t, err)
	})

	t.Run("returns nothing without a payload", func(t *testing.T) {
		empty, err := NewClient(context.Background())
		require.NoError(t, err)
		all, err := GetInterleaveRankers[caseRankerConfig](empty)
		require.NoError(t, err)
		require.Empty(t, all)
	})
}

// A payload update during a call must not pair one payload's definition with
// another's flag: every result is one of the two payloads' own outcomes.
func TestInterleaveConcurrentPayloadUpdates(t *testing.T) {
	ctx := context.Background()
	// The second payload has no definition, so it serves the fallback config.
	// Its flag names the second ranker, which only a definition from the first
	// payload could serve.
	const other = `{"features": {"$interleave:search": {"defaultValue": "buyers-pick"}}, "interleavings": {}}`
	parent := testInterleaveClient(t, testInterleavePayload)
	interleaved := []string{"a", "b", "x", "c", "d", "y", "e", "z"}

	stop := make(chan struct{})
	var updates sync.WaitGroup
	updates.Add(1)
	go func() {
		defer updates.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			payload := testInterleavePayload
			if i%2 == 0 {
				payload = other
			}
			if err := parent.UpdateFromApiResponseJSON(payload); err != nil {
				t.Error(err)
				return
			}
		}
	}()

	var exposures atomic.Int64
	var interleavedCalls atomic.Int64
	var calls sync.WaitGroup
	for g := 0; g < 8; g++ {
		calls.Add(1)
		go func(g int) {
			defer calls.Done()
			client, err := parent.WithAttributes(Attributes{"id": "u" + strconv.Itoa(g)})
			if err != nil {
				t.Error(err)
				return
			}
			client, _ = client.WithInterleaveExposureCallback(func(context.Context, *InterleaveExposure, any) { exposures.Add(1) })
			for i := 0; i < 500; i++ {
				res, err := Interleave(ctx, client, testInterleaveOptions())
				if err != nil {
					t.Error(err)
					return
				}
				switch {
				case res.InExperiment:
					interleavedCalls.Add(1)
					if !slices.Equal(res.Result, interleaved) || res.TrackingProps.ExperimentID != "search-tk" {
						t.Errorf("interleaved result %v %+v", res.Result, res.TrackingProps)
					}
				case res.Variation != "" || !slices.Equal(res.Result, testInterleaveLists["fallback"]):
					// A definition paired with the other payload's flag would
					// serve the second ranker
					t.Errorf("mixed payloads: variation %q result %v", res.Variation, res.Result)
				}
			}
		}(g)
	}
	calls.Wait()
	close(stop)
	updates.Wait()
	require.Equal(t, interleavedCalls.Load(), exposures.Load())
}

func BenchmarkTeamDraft(b *testing.B) {
	for _, size := range []int{20, 100, 1000} {
		// Half of each list is shared with the other, in a different order
		var ids [2][]string
		for i := 0; i < size; i++ {
			ids[0] = append(ids[0], "item-"+strconv.Itoa(i))
			ids[1] = append(ids[1], "item-"+strconv.Itoa((i*7+size/2)%(size+size/2)))
		}
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				teamDraft(ids, func(round int) int { return round & 1 }, 0)
			}
		})
	}
}

func BenchmarkInterleave(b *testing.B) {
	client := testInterleaveClient(b, testInterleavePayload)
	for _, size := range []int{20, 100} {
		lists := map[string][]string{}
		for i := 0; i < size; i++ {
			lists["popular"] = append(lists["popular"], "item-"+strconv.Itoa(i))
			lists["buyers"] = append(lists["buyers"], "item-"+strconv.Itoa((i*7+size/2)%(size+size/2)))
		}
		opts := testInterleaveOptions()
		opts.GetList = func(_ context.Context, config caseRankerConfig) ([]string, error) {
			return lists[config.List], nil
		}
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := Interleave(context.Background(), client, opts); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
