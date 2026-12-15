package growthbook

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const interleaveFlagJSON = `{"$interleave:search": {"defaultValue": "popular", "rules": [
	{"id": "$interleave:search", "force": {"interleave": true}, "hashAttribute": "id", "seed": "il-seed", "hashVersion": 2}
]}}`

const interleaveDefJSON = `{
	"trackingKey": "search-tk", "hashAttribute": "id", "seed": "il-seed",
	"variations": [
		{"key": "popular", "config": {"algorithm": "popular"}},
		{"key": "buyers-pick", "config": {"algorithm": "buyers-pick"}}
	]
}`

const interleaveDefsJSON = `{"search": ` + interleaveDefJSON + `}`

type testRankerConfig struct {
	Algorithm string `json:"algorithm"`
}

var interleaveTestRankers = []InterleaveRanker[testRankerConfig]{
	{Key: "popular", Config: testRankerConfig{Algorithm: "popular"}},
	{Key: "buyers-pick", Config: testRankerConfig{Algorithm: "buyers-pick"}},
}

// testRankers and testRankersForKey are the accessors with the test config
// type, for payloads whose configs decode into it.
func testRankers(t *testing.T, client *Client) map[string][]InterleaveRanker[testRankerConfig] {
	t.Helper()
	rankers, err := InterleaveRankers[testRankerConfig](client)
	require.NoError(t, err)
	return rankers
}

func testRankersForKey(t *testing.T, client *Client, key string) []InterleaveRanker[testRankerConfig] {
	t.Helper()
	rankers, err := InterleaveRankersForKey[testRankerConfig](client, key)
	require.NoError(t, err)
	return rankers
}

func interleaveClient(t *testing.T, features, interleavings string, opts ...ClientOption) *Client {
	t.Helper()
	client, err := NewClient(context.Background(), append([]ClientOption{withSilentTestLogger()}, opts...)...)
	require.NoError(t, err)
	require.NoError(t, client.UpdateFromApiResponseJSON(`{
		"features": `+features+`,
		"interleavings": `+interleavings+`,
		"dateUpdated": "2030-01-01T00:00:00Z"
	}`))
	return client
}

func TestInterleaveRankers(t *testing.T) {
	ctx := context.Background()

	t.Run("returns every interleaving's rankers in control-first order", func(t *testing.T) {
		client := interleaveClient(t, interleaveFlagJSON, interleaveDefsJSON)
		require.Equal(t, map[string][]InterleaveRanker[testRankerConfig]{"search": interleaveTestRankers}, testRankers(t, client))
	})

	t.Run("returns every usable interleaving", func(t *testing.T) {
		flags := `{"$interleave:search": {}, "$interleave:home": {}, "$interleave:feed": {}}`
		defs := `{"search": ` + interleaveDefJSON + `, "home": ` + interleaveDefJSON + `, "feed": ` + interleaveDefJSON + `}`
		client := interleaveClient(t, flags, defs)
		require.Equal(t, map[string][]InterleaveRanker[testRankerConfig]{
			"search": interleaveTestRankers, "home": interleaveTestRankers, "feed": interleaveTestRankers,
		}, testRankers(t, client))

		reduced, err := client.ReducePayload(ReducePayloadOptions{})
		require.NoError(t, err)
		var out map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(reduced, &out))
		require.JSONEq(t, defs, string(out["interleavings"]))
	})

	t.Run("returns the rankers for a single key", func(t *testing.T) {
		client := interleaveClient(t, interleaveFlagJSON, interleaveDefsJSON)
		require.Equal(t, interleaveTestRankers, testRankersForKey(t, client, "search"))
		require.Nil(t, testRankersForKey(t, client, "missing"))
	})

	t.Run("returns nothing before a payload loads and when it has no interleavings", func(t *testing.T) {
		client, err := NewClient(ctx)
		require.NoError(t, err)
		require.Empty(t, testRankers(t, client))
		require.NotNil(t, testRankers(t, client))
		require.Nil(t, testRankersForKey(t, client, "search"))

		require.NoError(t, client.SetJSONFeatures(interleaveFlagJSON))
		require.Empty(t, testRankers(t, client))
	})

	t.Run("reads the payload off a child client", func(t *testing.T) {
		client := interleaveClient(t, interleaveFlagJSON, interleaveDefsJSON)
		child, err := client.WithAttributes(Attributes{"id": "u2"})
		require.NoError(t, err)
		require.Equal(t, map[string][]InterleaveRanker[testRankerConfig]{"search": interleaveTestRankers}, testRankers(t, child))
	})

	t.Run("ignores targeting, since a pre-compute job has no user yet", func(t *testing.T) {
		targeted := `{"$interleave:search": {"defaultValue": "popular", "rules": [
			{"id": "$interleave:search", "condition": {"country": "US"}, "force": {"interleave": true}}
		]}}`
		client := interleaveClient(t, targeted, interleaveDefsJSON, WithAttributes(Attributes{"id": "u1"}))
		require.Equal(t, "popular", client.EvalFeature(ctx, "$interleave:search").Value)
		require.Equal(t, interleaveTestRankers, testRankersForKey(t, client, "search"))
	})

	t.Run("skips a definition that isn't exactly two rankers", func(t *testing.T) {
		client := interleaveClient(t, interleaveFlagJSON, `{"search": {
			"trackingKey": "search-tk", "hashAttribute": "id", "seed": "il-seed",
			"variations": [{"key": "popular", "config": {"algorithm": "popular"}}]
		}}`)
		require.Empty(t, testRankers(t, client))
		require.Nil(t, testRankersForKey(t, client, "search"))

		client = interleaveClient(t, interleaveFlagJSON, `{"search": {"variations": [
			{"key": "a", "config": {}}, {"key": "b", "config": {}}, {"key": "c", "config": {}}
		]}}`)
		require.Nil(t, testRankersForKey(t, client, "search"))
	})

	t.Run("skips a null definition and one with no usable variations", func(t *testing.T) {
		flags := `{"$interleave:a": {}, "$interleave:b": {}, "$interleave:c": {}, "$interleave:d": {}, "$interleave:search": {}}`
		client := interleaveClient(t, flags, `{
			"a": null,
			"b": {"trackingKey": "b"},
			"c": {"variations": "junk"},
			"d": 5,
			"search": `+interleaveDefJSON+`
		}`)
		require.Equal(t, map[string][]InterleaveRanker[testRankerConfig]{"search": interleaveTestRankers}, testRankers(t, client))
		for _, key := range []string{"a", "b", "c", "d"} {
			require.Nil(t, testRankersForKey(t, client, key))
		}
	})

	t.Run("skips a definition whose $interleave feature isn't in the payload", func(t *testing.T) {
		client := interleaveClient(t, `{"other": {"defaultValue": 1}}`, interleaveDefsJSON)
		require.Empty(t, testRankers(t, client))
		require.Nil(t, testRankersForKey(t, client, "search"))
	})

	t.Run("every call decodes its own configs", func(t *testing.T) {
		type config struct {
			Weights []float64 `json:"weights"`
		}
		client := interleaveClient(t, interleaveFlagJSON, `{}`)
		require.NoError(t, client.UpdateFromApiResponse(&FeatureApiResponse{
			DateUpdated: time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC),
			Interleavings: InterleavingDefinitions{"search": {Variations: []InterleavingVariation{
				{Key: "a", Config: json.RawMessage(`{"weights": [0.2, 0.8]}`)},
				{Key: "b"},
			}}},
		}))
		want := []InterleaveRanker[config]{{Key: "a", Config: config{Weights: []float64{0.2, 0.8}}}, {Key: "b"}}
		mine, err := InterleaveRankersForKey[config](client, "search")
		require.NoError(t, err)
		require.Equal(t, want, mine)
		mine[0].Key = "tampered"
		mine[0].Config.Weights[0] = 99
		all, err := InterleaveRankers[config](client)
		require.NoError(t, err)
		require.Equal(t, map[string][]InterleaveRanker[config]{"search": want}, all)
	})

	t.Run("a config that doesn't fit the type is an error", func(t *testing.T) {
		type wrong struct {
			Algorithm int `json:"algorithm"`
		}
		client := interleaveClient(t, interleaveFlagJSON, interleaveDefsJSON)
		rankers, err := InterleaveRankersForKey[wrong](client, "search")
		require.ErrorContains(t, err, `config of ranker "popular" of interleaving "search"`)
		require.Nil(t, rankers)
	})

	t.Run("an experiment whose config doesn't fit is reported and the others returned", func(t *testing.T) {
		flags := `{"$interleave:search": {}, "$interleave:feed": {}}`
		defs := `{"search": ` + interleaveDefJSON + `, "feed": {"variations": [
			{"key": "a", "config": {"algorithm": "a"}}, {"key": "b", "config": {"algorithm": 2}}
		]}}`
		client := interleaveClient(t, flags, defs)
		rankers, err := InterleaveRankers[testRankerConfig](client)
		require.ErrorContains(t, err, `config of ranker "b" of interleaving "feed"`)
		require.Equal(t, map[string][]InterleaveRanker[testRankerConfig]{"search": interleaveTestRankers}, rankers)
	})

	t.Run("a ranker without a config has the zero config", func(t *testing.T) {
		client := interleaveClient(t, interleaveFlagJSON, `{"search": {"variations": [{"key": "a"}, {"key": "b", "config": null}]}}`)
		require.Equal(t, []InterleaveRanker[testRankerConfig]{{Key: "a"}, {Key: "b"}}, testRankersForKey(t, client, "search"))
	})

	t.Run("keeps every digit of a large integer in a config", func(t *testing.T) {
		type config struct {
			ModelID int64   `json:"modelId"`
			Boost   float64 `json:"boost"`
		}
		const defs = `{"search": {"variations": [
			{"key": "a", "config": {"modelId": 9007199254740993, "boost": 1.5}},
			{"key": "b"}
		]}}`
		key := bytes.Repeat([]byte{7}, 16)
		encryptedClient, err := NewClient(ctx, withSilentTestLogger(), WithDecryptionKey(base64.StdEncoding.EncodeToString(key)))
		require.NoError(t, err)
		require.NoError(t, encryptedClient.UpdateFromApiResponseJSON(`{
			"features": `+interleaveFlagJSON+`,
			"encryptedInterleavings": "`+encryptJSON(t, key, defs)+`",
			"dateUpdated": "2030-01-01T00:00:00Z"
		}`))

		for name, client := range map[string]*Client{
			"plain":     interleaveClient(t, interleaveFlagJSON, defs),
			"encrypted": encryptedClient,
		} {
			rankers, err := InterleaveRankersForKey[config](client, "search")
			require.NoError(t, err, name)
			require.Equal(t, config{ModelID: 9007199254740993, Boost: 1.5}, rankers[0].Config, name)
		}
	})
}

// reducedInterleavings returns the interleavings section Client.ReducePayload
// emits, or "" when it emits none.
func reducedInterleavings(t *testing.T, client *Client) string {
	t.Helper()
	reduced, err := client.ReducePayload(ReducePayloadOptions{})
	require.NoError(t, err)
	var out map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(reduced, &out))
	return string(out["interleavings"])
}

func TestInterleavingPayloadSectionSemantics(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 16)
	withKey := WithDecryptionKey(base64.StdEncoding.EncodeToString(key))
	update := func(t *testing.T, client *Client, section string) {
		t.Helper()
		require.NoError(t, client.UpdateFromApiResponseJSON(`{
			"features": `+interleaveFlagJSON+section+`,
			"dateUpdated": "2030-01-02T00:00:00Z"
		}`))
	}

	t.Run("a features payload without the section clears the definitions", func(t *testing.T) {
		// What the server sends once the last interleaving stops
		client := interleaveClient(t, interleaveFlagJSON, interleaveDefsJSON)
		require.NoError(t, client.UpdateFromApiResponseJSON(`{
			"features": {"other": {"defaultValue": 1}},
			"dateUpdated": "2030-01-02T00:00:00Z"
		}`))
		require.Empty(t, testRankers(t, client))
		reduced, err := client.ReducePayload(ReducePayloadOptions{})
		require.NoError(t, err)
		require.JSONEq(t, `{"dateUpdated": "2030-01-02T00:00:00Z", "features": {"other": {"defaultValue": 1}},
			"experiments": [], "savedGroups": {}}`, string(reduced))
	})

	t.Run("a payload without features or the section keeps the definitions", func(t *testing.T) {
		client := interleaveClient(t, interleaveFlagJSON, interleaveDefsJSON)
		require.NoError(t, client.UpdateFromApiResponseJSON(`{
			"savedGroups": {"g": ["a"]},
			"dateUpdated": "2030-01-02T00:00:00Z"
		}`))
		require.Equal(t, interleaveTestRankers, testRankersForKey(t, client, "search"))
		require.JSONEq(t, interleaveDefsJSON, reducedInterleavings(t, client))
	})

	t.Run("a payload with only the section counts as an update", func(t *testing.T) {
		client := interleaveClient(t, interleaveFlagJSON, `{}`)
		applied, _, err := client.applyApiResponseJSON(context.Background(), `{
			"interleavings": `+interleaveDefsJSON+`,
			"dateUpdated": "2030-01-02T00:00:00Z"
		}`)
		require.NoError(t, err)
		require.True(t, applied)
		require.Equal(t, interleaveTestRankers, testRankersForKey(t, client, "search"))
	})

	t.Run("an explicit empty or null section clears them, even without features", func(t *testing.T) {
		for _, section := range []string{`{}`, `null`, `[]`} {
			client := interleaveClient(t, interleaveFlagJSON, interleaveDefsJSON)
			applied, _, err := client.applyApiResponseJSON(context.Background(), `{
				"interleavings": `+section+`,
				"dateUpdated": "2030-01-02T00:00:00Z"
			}`)
			require.NoError(t, err)
			require.True(t, applied, section)
			require.Empty(t, testRankers(t, client), section)
			require.JSONEq(t, `{}`, reducedInterleavings(t, client), section)
		}
	})

	t.Run("features that keep the flag but carry no section clear them", func(t *testing.T) {
		client := interleaveClient(t, interleaveFlagJSON, interleaveDefsJSON)
		update(t, client, "")
		require.Empty(t, testRankers(t, client))
		require.Empty(t, reducedInterleavings(t, client))
	})

	t.Run("a plaintext section wins over an undecodable encrypted one", func(t *testing.T) {
		client := interleaveClient(t, interleaveFlagJSON, `{}`, withKey)
		update(t, client, `, "interleavings": `+interleaveDefsJSON+`, "encryptedInterleavings": "not-encrypted"`)
		require.Equal(t, interleaveTestRankers, testRankersForKey(t, client, "search"))
		require.JSONEq(t, interleaveDefsJSON, reducedInterleavings(t, client))
	})

	t.Run("reads an encrypted section", func(t *testing.T) {
		client, err := NewClient(context.Background(), withKey, withSilentTestLogger())
		require.NoError(t, err)
		update(t, client, `, "encryptedInterleavings": "`+encryptJSON(t, key, interleaveDefsJSON)+`"`)
		require.Equal(t, interleaveTestRankers, testRankersForKey(t, client, "search"))
	})

	t.Run("a failed decryption drops the definitions, like the JS SDK", func(t *testing.T) {
		client := interleaveClient(t, interleaveFlagJSON, interleaveDefsJSON, withKey)
		update(t, client, `, "encryptedInterleavings": "not-encrypted"`)
		require.Empty(t, testRankers(t, client))
	})

	t.Run("ReducePayload emits the decrypted section without the ciphertext", func(t *testing.T) {
		client, err := NewClient(context.Background(), withKey, withSilentTestLogger())
		require.NoError(t, err)
		update(t, client, `, "encryptedInterleavings": "`+encryptJSON(t, key, interleaveDefsJSON)+`"`)
		reduced, err := client.ReducePayload(ReducePayloadOptions{})
		require.NoError(t, err)
		var out map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(reduced, &out))
		require.NotContains(t, out, "encryptedInterleavings")
		require.JSONEq(t, interleaveDefsJSON, string(out["interleavings"]))
	})

	t.Run("ReducePayload drops a definition whose flag the filters removed", func(t *testing.T) {
		features := `{"$interleave:search": {"defaultValue": "popular", "metadata": {"projects": ["a"]}},
			"banner": {"defaultValue": 1, "metadata": {"projects": ["b"]}}}`
		client := interleaveClient(t, features, interleaveDefsJSON)
		for _, tc := range []struct {
			project string
			want    string
		}{{"a", interleaveDefsJSON}, {"b", `{}`}} {
			reduced, err := client.ReducePayload(ReducePayloadOptions{Include: PayloadFilters{Projects: []string{tc.project}}})
			require.NoError(t, err)
			var out map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(reduced, &out))
			require.JSONEq(t, tc.want, string(out["interleavings"]), tc.project)
		}
	})
}

func TestInterleaveRankersConcurrentWithUpdates(t *testing.T) {
	client := interleaveClient(t, interleaveFlagJSON, interleaveDefsJSON)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			_ = client.UpdateFromApiResponseJSON(`{
				"features": ` + interleaveFlagJSON + `,
				"interleavings": ` + interleaveDefsJSON + `,
				"dateUpdated": "2030-01-02T00:00:00Z"
			}`)
		}
	}()
	for i := 0; i < 200; i++ {
		require.Len(t, testRankers(t, client)["search"], 2)
		require.Len(t, testRankersForKey(t, client, "search"), 2)
	}
	<-done
}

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

// allKnownIDs gives teamDraft lists whose ids are all in memory
func allKnownIDs(ids [2][]string) [2]draftIDs {
	return [2]draftIDs{{known: ids[0], size: len(ids[0])}, {known: ids[1], size: len(ids[1])}}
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
		picks := teamDraft(allKnownIDs(ids), func(round int) int {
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

// defaultDraftIDs interleaves a list both rankers return, with no GetItemID,
// and returns the ids the exposure recorded, or nil when it wasn't interleaved.
func defaultDraftIDs[T any](t *testing.T, client *Client, items ...T) []string {
	t.Helper()
	var exposure *InterleaveExposure
	client, err := client.WithInterleaveExposureCallback(func(_ context.Context, e *InterleaveExposure, _ any) { exposure = e })
	require.NoError(t, err)
	res, err := Interleave(context.Background(), client, InterleaveOptions[T, caseRankerConfig]{
		Key:     "search",
		GetList: func(context.Context, caseRankerConfig) ([]T, error) { return items, nil },
	})
	require.NoError(t, err)
	if !res.InExperiment {
		require.Nil(t, exposure)
		return nil
	}
	ids := make([]string, len(exposure.Items))
	for i, item := range exposure.Items {
		ids[i] = item.ItemID
	}
	return ids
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

	t.Run("struct items are identified by their id field", func(t *testing.T) {
		type tagged struct {
			ID  string // not the id: the tag wins
			SKU string `json:"id,omitempty"`
		}
		type named struct{ ID int64 }
		type lower struct{ Id uint8 }
		type base struct{ ID string }
		type embedded struct {
			base
			Name string
		}
		type viaPointer struct{ *base }

		require.Equal(t, []string{"s1", "s2"}, defaultDraftIDs(t, client, tagged{ID: "same", SKU: "s1"}, tagged{ID: "same", SKU: "s2"}))
		require.Equal(t, []string{"9007199254740993", "-7"}, defaultDraftIDs(t, client, named{ID: 9007199254740993}, named{ID: -7}))
		require.Equal(t, []string{"1", "255"}, defaultDraftIDs(t, client, lower{Id: 1}, lower{Id: 255}))
		require.Equal(t, []string{"a", "b"}, defaultDraftIDs(t, client, embedded{base: base{ID: "a"}}, embedded{base: base{ID: "b"}}))
		require.Equal(t, []string{"1", "2"}, defaultDraftIDs(t, client, &named{ID: 1}, &named{ID: 2}))
		// A struct's own id comes before an embedded struct's, tagged or not
		type ownTag struct {
			tagged
			Code string `json:"id"`
		}
		type ownName struct {
			tagged
			Id string
		}
		require.Equal(t, []string{"c1", "c2"}, defaultDraftIDs(t, client, ownTag{tagged{SKU: "same"}, "c1"}, ownTag{tagged{SKU: "same"}, "c2"}))
		require.Equal(t, []string{"c1", "c2"}, defaultDraftIDs(t, client, ownName{tagged{SKU: "same"}, "c1"}, ownName{tagged{SKU: "same"}, "c2"}))
		// An item without an id serves the first ranker: a nil pointer, a nil
		// embedded pointer and an empty id
		require.Nil(t, defaultDraftIDs(t, client, &named{ID: 1}, nil))
		require.Nil(t, defaultDraftIDs(t, client, viaPointer{base: &base{ID: "a"}}, viaPointer{}))
		require.Nil(t, defaultDraftIDs(t, client, tagged{SKU: "s1"}, tagged{ID: "set"}))
	})

	t.Run("items without an id field and no GetItemID are an error, interleaved or not", func(t *testing.T) {
		type product struct {
			SKU string
			ID  float64
			id  string
		}
		_ = product{}.id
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

	t.Run("GetItemID is called once per item in a capped draft too", func(t *testing.T) {
		// Lists without repeats, in every order of three shared items
		orders := [][]string{{"a", "b", "c"}, {"a", "c", "b"}, {"b", "a", "c"}, {"b", "c", "a"}, {"c", "a", "b"}, {"c", "b", "a"}}
		for _, first := range orders {
			for _, second := range orders {
				for maxItems := 1; maxItems <= 3; maxItems++ {
					lists := map[string][]string{"popular": append(slices.Clone(first), "p"), "buyers": append(slices.Clone(second), "q")}
					var calls atomic.Int64
					opts := testInterleaveOptions()
					opts.MaxItems = maxItems
					opts.GetList = func(_ context.Context, config caseRankerConfig) ([]string, error) { return lists[config.List], nil }
					opts.GetItemID = func(item string) string {
						calls.Add(1)
						return item
					}
					res, err := Interleave(ctx, client, opts)
					require.NoError(t, err)
					require.True(t, res.InExperiment)
					require.EqualValues(t, 8, calls.Load(), "%v %v max %d", first, second, maxItems)
				}
			}
		}
	})

	t.Run("a capped draft only keeps the ids it reads", func(t *testing.T) {
		// 10,000 candidates and a page of 5: every item is still checked for
		// an id, including the last
		long := make([]string, 10000)
		for i := range long {
			long[i] = "item-" + strconv.Itoa(i)
		}
		noID := append(append([]string{}, long...), "")
		opts := testInterleaveOptions()
		opts.MaxItems = 5
		opts.GetList = func(_ context.Context, config caseRankerConfig) ([]string, error) {
			if config.List == "popular" {
				return long, nil
			}
			return noID, nil
		}
		res, err := Interleave(ctx, client, opts)
		require.NoError(t, err)
		require.False(t, res.InExperiment)
		require.Equal(t, long[:5], res.Result)

		noID[len(noID)-1] = "last"
		allocs := testing.AllocsPerRun(20, func() {
			res, err = Interleave(ctx, client, opts)
		})
		require.NoError(t, err)
		require.True(t, res.InExperiment)
		require.Len(t, res.Result, 5)
		require.Less(t, allocs, 60.0)
	})

	t.Run("a list that repeats an item is read past the ids kept", func(t *testing.T) {
		repeats := []string{"a", "a", "a", "a", "a", "a", "b", "c"}
		opts := testInterleaveOptions()
		opts.MaxItems = 2
		opts.GetList = func(_ context.Context, config caseRankerConfig) ([]string, error) {
			if config.List == "popular" {
				return repeats, nil
			}
			return []string{"a"}, nil
		}
		res, err := Interleave(ctx, client, opts)
		require.NoError(t, err)
		require.Equal(t, []string{"a", "b"}, res.Result)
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

	t.Run("appending to a list that wasn't interleaved doesn't write into the ranker's", func(t *testing.T) {
		for _, maxItems := range []int{0, 2} {
			list := make([]string, 3, 8)
			copy(list, []string{"a", "b", "c"})
			res, err := Interleave(ctx, client, InterleaveOptions[string, caseRankerConfig]{
				Key: "search", Disabled: true, MaxItems: maxItems,
				GetList: func(context.Context, caseRankerConfig) ([]string, error) { return list, nil },
			})
			require.NoError(t, err)
			_ = append(res.Result, "appended")
			require.Equal(t, []string{"a", "b", "c", ""}, list[:4])
		}
	})

	t.Run("nil arguments are errors", func(t *testing.T) {
		_, err := Interleave(ctx, nil, testInterleaveOptions())
		require.ErrorContains(t, err, "needs a client")
		for _, disabled := range []bool{false, true} {
			opts := testInterleaveOptions()
			opts.Disabled = disabled
			//nolint:staticcheck // a nil context is the case under test
			_, err = Interleave(nil, client, opts)
			require.ErrorContains(t, err, "needs a context")
		}
	})

	t.Run("the reason says why a list was not interleaved", func(t *testing.T) {
		reason := func(c *Client, change func(*InterleaveOptions[string, caseRankerConfig])) InterleaveReason {
			opts := testInterleaveOptions()
			if change != nil {
				change(&opts)
			}
			res, err := Interleave(ctx, c, opts)
			require.NoError(t, err)
			require.Equal(t, res.Reason == "", res.InExperiment)
			return res.Reason
		}
		noAttributes, err := client.WithAttributes(Attributes{})
		require.NoError(t, err)
		notTargeted := testInterleaveClient(t, strings.Replace(testInterleavePayload, `"coverage": 1`, `"coverage": 0`, 1))
		unloaded, err := NewClient(ctx, withSilentTestLogger())
		require.NoError(t, err)

		require.Empty(t, reason(client, nil))
		require.Equal(t, InterleaveReasonDisabled, reason(client, func(o *InterleaveOptions[string, caseRankerConfig]) { o.Disabled = true }))
		require.Equal(t, InterleaveReasonNoExperiment, reason(client, func(o *InterleaveOptions[string, caseRankerConfig]) { o.Key = "serach" }))
		require.Equal(t, InterleaveReasonNoExperiment, reason(unloaded, nil))
		require.Equal(t, InterleaveReasonNotTargeted, reason(notTargeted, nil))
		require.Equal(t, InterleaveReasonNoHashAttribute, reason(noAttributes, nil))
		require.Equal(t, InterleaveReasonNoItemID, reason(client, func(o *InterleaveOptions[string, caseRankerConfig]) {
			o.GetItemID = func(string) string { return "" }
		}))
		require.Equal(t, InterleaveReasonRankerFailed, reason(client, func(o *InterleaveOptions[string, caseRankerConfig]) {
			o.GetList = func(_ context.Context, config caseRankerConfig) ([]string, error) {
				if config.List == "buyers" {
					return nil, errors.New("down")
				}
				return testInterleaveLists[config.List], nil
			}
		}))
	})
}

func TestInterleaveEventProperties(t *testing.T) {
	ctx := context.Background()
	client := testInterleaveClient(t, testInterleavePayload)

	res, err := Interleave(ctx, client, testInterleaveOptions())
	require.NoError(t, err)
	require.True(t, res.InExperiment)
	require.Equal(t, EventProperties{"item_id": "a", "experiment_id": "search-tk", "ranking_id": "r1"}, res.EventProperties("a"))

	opts := testInterleaveOptions()
	opts.Disabled = true
	res, err = Interleave(ctx, client, opts)
	require.NoError(t, err)
	require.Equal(t, EventProperties{"item_id": "a"}, res.EventProperties("a"))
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
		client := testInterleaveClient(t, payload(`{"list": "popular"}`, `{"list": 1}`))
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
		var logs bytes.Buffer
		client := testInterleaveClient(t, testInterleavePayload, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
		res, err := Interleave(ctx, client, opts)
		require.NoError(t, err)
		require.False(t, res.InExperiment)
		require.Equal(t, "popular", res.Variation)
		require.Equal(t, testInterleaveLists["popular"], res.Result)
		// The log carries the stack, which is what locates the panic
		require.Contains(t, logs.String(), "GetList panicked: boom")
		require.Contains(t, logs.String(), "interleave_test.go:")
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
		res, err := Interleave(ctx, client, opts)
		require.ErrorContains(t, err, "interleave panicked: boom")
		require.Nil(t, res)
		require.True(t, secondDone.Load())
	})

	t.Run("a panic in the list being served or in GetItemID is an error", func(t *testing.T) {
		opts := testInterleaveOptions()
		opts.Disabled = true
		opts.GetList = func(context.Context, caseRankerConfig) ([]string, error) { panic("boom") }
		res, err := Interleave(ctx, client, opts)
		require.ErrorContains(t, err, "interleave panicked: boom")
		require.Nil(t, res)

		opts = testInterleaveOptions()
		opts.GetItemID = func(string) string { panic("no id") }
		res, err = Interleave(ctx, client, opts)
		require.ErrorContains(t, err, "interleave panicked: no id")
		require.Nil(t, res)

		// A nil fallback config that GetList doesn't expect
		res, err = Interleave(ctx, client, InterleaveOptions[string, *caseRankerConfig]{
			Key:     "missing",
			GetList: func(_ context.Context, config *caseRankerConfig) ([]string, error) { return []string{config.List}, nil },
		})
		require.ErrorContains(t, err, "interleave panicked")
		require.Nil(t, res)
	})

	t.Run("a second ranker that exits its goroutine serves the first", func(t *testing.T) {
		opts := testInterleaveOptions()
		opts.GetList = func(_ context.Context, config caseRankerConfig) ([]string, error) {
			if config.List == "buyers" {
				runtime.Goexit()
			}
			return testInterleaveLists[config.List], nil
		}
		res, err := Interleave(ctx, client, opts)
		require.NoError(t, err)
		require.False(t, res.InExperiment)
		require.Equal(t, InterleaveReasonRankerFailed, res.Reason)
		require.Equal(t, testInterleaveLists["popular"], res.Result)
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

	t.Run("exposures that nothing records are warned about once per client", func(t *testing.T) {
		var logs bytes.Buffer
		client := testInterleaveClient(t, testInterleavePayload, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
		child, err := client.WithAttributes(Attributes{"id": "u2"})
		require.NoError(t, err)
		for _, c := range []*Client{client, child, client} {
			res, err := Interleave(ctx, c, testInterleaveOptions())
			require.NoError(t, err)
			require.True(t, res.InExperiment)
		}
		require.Equal(t, 1, strings.Count(logs.String(), "Interleave exposures are not being recorded"))
		require.Equal(t, 1, strings.Count(logs.String(), "\n"))
	})

	t.Run("nothing is logged when the callback records them", func(t *testing.T) {
		var logs bytes.Buffer
		client := testInterleaveClient(t, testInterleavePayload, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
			WithInterleaveExposureCallback(func(context.Context, *InterleaveExposure, any) {}))
		_, err := Interleave(ctx, client, testInterleaveOptions())
		require.NoError(t, err)
		require.Empty(t, logs.String())
	})

	t.Run("a callback changing its exposure doesn't change the event", func(t *testing.T) {
		var items []InterleavedItem
		client := testInterleaveClient(t, testInterleavePayload,
			WithInterleaveExposureCallback(func(_ context.Context, e *InterleaveExposure, _ any) {
				e.HashValue = "changed"
				e.Items[0].ItemID = "changed"
				e.Items = nil
			}),
			WithEventLogger(func(_ context.Context, name string, props EventProperties, _ *EventUserContext) {
				if name == EventInterleaveExposure {
					require.Equal(t, "u1", props["hashValue"])
					items = props["items"].([]InterleavedItem)
				}
			}))
		_, err := Interleave(ctx, client, testInterleaveOptions())
		require.NoError(t, err)
		require.Len(t, items, 8)
		require.NotEqual(t, "changed", items[0].ItemID)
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
				teamDraft(allKnownIDs(ids), func(round int) int { return round & 1 }, 0)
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
