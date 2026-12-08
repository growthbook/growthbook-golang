package growthbook

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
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
		applied, _, err := client.applyApiResponseJSON(`{
			"interleavings": ` + interleaveDefsJSON + `,
			"dateUpdated": "2030-01-02T00:00:00Z"
		}`)
		require.NoError(t, err)
		require.True(t, applied)
		require.Equal(t, interleaveTestRankers, testRankersForKey(t, client, "search"))
	})

	t.Run("an explicit empty or null section clears them, even without features", func(t *testing.T) {
		for _, section := range []string{`{}`, `null`, `[]`} {
			client := interleaveClient(t, interleaveFlagJSON, interleaveDefsJSON)
			applied, _, err := client.applyApiResponseJSON(`{
				"interleavings": ` + section + `,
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
