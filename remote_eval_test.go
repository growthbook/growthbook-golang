package growthbook

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// releaser returns a function that closes ch at most once. Tests that hold a
// server handler on ch call it to release the handler and also defer it, so a
// failed assertion that stops the test early still unblocks the handler before
// the deferred srv.Close waits for it.
func releaser(ch chan struct{}) func() {
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

func newRemoteEvalClient(t *testing.T, ts *testServer, opts ...ClientOption) *Client {
	t.Helper()
	base := []ClientOption{
		WithHttpClient(ts.http.Client()),
		WithApiHost(ts.http.URL),
		WithClientKey("k"),
		WithRemoteEval(true),
	}
	client, err := NewClient(context.TODO(), append(base, opts...)...)
	require.NoError(t, err)
	return client
}

func TestRemoteEvalConfigValidation(t *testing.T) {
	ctx := context.TODO()

	_, err := NewClient(ctx, WithRemoteEval(true))
	require.ErrorIs(t, err, ErrRemoteEvalNoClientKey)

	_, err = NewClient(ctx, WithRemoteEval(true), WithClientKey("k"), WithDecryptionKey("key"))
	require.ErrorIs(t, err, ErrRemoteEvalDecryptionKey)

	_, err = NewClient(ctx, WithRemoteEval(true), WithClientKey("k"), WithSseDataSource())
	require.ErrorIs(t, err, ErrRemoteEvalWithDataSource)
}

// The default apiHost is the GrowthBook Cloud CDN, which has no remote-eval
// endpoint, so forgetting WithApiHost must fail at construction rather than on
// every request.
func TestRemoteEvalRejectsGrowthBookCloud(t *testing.T) {
	ctx := context.TODO()

	_, err := NewClient(ctx, WithRemoteEval(true), WithClientKey("k"))
	require.ErrorIs(t, err, ErrRemoteEvalCloudHost, "default apiHost")

	for _, host := range []string{
		"https://cdn.growthbook.io",
		"https://CDN.GrowthBook.io/",
		"https://growthbook.io",
		"https://api.growthbook.io:443",
	} {
		_, err := NewClient(ctx, WithRemoteEval(true), WithClientKey("k"), WithApiHost(host))
		require.ErrorIs(t, err, ErrRemoteEvalCloudHost, host)
	}

	for _, host := range []string{
		"https://proxy.example.com",
		"http://localhost:3300",
		"https://notgrowthbook.io",
		"https://growthbook.io.example.com",
	} {
		_, err := NewClient(ctx, WithRemoteEval(true), WithClientKey("k"), WithApiHost(host))
		require.NoError(t, err, host)
	}

	// A child enabling remote eval on a client left on the default host.
	parent, err := NewClient(ctx, WithClientKey("k"))
	require.NoError(t, err)
	_, err = parent.WithRemoteEval(true)
	require.ErrorIs(t, err, ErrRemoteEvalCloudHost)
}

func TestRemoteEvalEvaluates(t *testing.T) {
	ts := startServer(http.StatusOK, []byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	defer ts.http.Close()

	client := newRemoteEvalClient(t, ts, WithAttributes(Attributes{"id": "1"}))
	require.NoError(t, client.EnsureLoaded(ctx))

	res := client.EvalFeature(ctx, "feat")
	require.Equal(t, "on", res.Value)
	require.Equal(t, DefaultValueResultSource, res.Source)
}

func TestRemoteEvalFeaturesReturnsLoadedSet(t *testing.T) {
	ts := startServer(http.StatusOK, []byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	defer ts.http.Close()

	client := newRemoteEvalClient(t, ts, WithAttributes(Attributes{"id": "1"}))
	require.Empty(t, client.Features())

	require.NoError(t, client.EnsureLoaded(ctx))

	require.Contains(t, client.Features(), "feat")
}

func TestRemoteEvalCachesByAttributes(t *testing.T) {
	ts := startServer(http.StatusOK, []byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	defer ts.http.Close()

	client := newRemoteEvalClient(t, ts, WithAttributes(Attributes{"id": "1"}))

	// Repeated evaluations for the same attributes hit the cache: one request.
	client.EvalFeature(ctx, "feat")
	client.EvalFeature(ctx, "feat")
	require.Equal(t, int32(1), ts.count.Load())

	// A different attribute set triggers a new remote request.
	child, err := client.WithAttributes(Attributes{"id": "2"})
	require.NoError(t, err)
	child.EvalFeature(ctx, "feat")
	require.Equal(t, int32(2), ts.count.Load())
}

func TestRemoteEvalCacheKeyAttributes(t *testing.T) {
	ts := startServer(http.StatusOK, []byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	defer ts.http.Close()

	client := newRemoteEvalClient(t, ts,
		WithAttributes(Attributes{"id": "1", "page": "home"}),
		WithCacheKeyAttributes([]string{"id"}),
	)
	client.EvalFeature(ctx, "feat")
	require.Equal(t, int32(1), ts.count.Load())

	// Changing a non-key attribute must NOT trigger a new request.
	sameKey, err := client.WithAttributes(Attributes{"id": "1", "page": "pricing"})
	require.NoError(t, err)
	sameKey.EvalFeature(ctx, "feat")
	require.Equal(t, int32(1), ts.count.Load())

	// Changing the key attribute triggers a new request.
	newKey, err := client.WithAttributes(Attributes{"id": "2", "page": "home"})
	require.NoError(t, err)
	newKey.EvalFeature(ctx, "feat")
	require.Equal(t, int32(2), ts.count.Load())
}

func TestRemoteEvalFailureFallsBackToUnknown(t *testing.T) {
	ts := startServer(http.StatusInternalServerError, []byte(""))
	defer ts.http.Close()

	client := newRemoteEvalClient(t, ts, WithAttributes(Attributes{"id": "1"}))

	// EnsureLoaded surfaces the error.
	require.Error(t, client.EnsureLoaded(ctx))

	// Evaluation does not panic and reports the feature as unknown.
	res := client.EvalFeature(ctx, "feat")
	require.Equal(t, UnknownFeatureResultSource, res.Source)
	require.False(t, res.On)
}

func TestRemoteEvalIgnoresNilFeaturesResponse(t *testing.T) {
	ts := startServer(http.StatusOK, []byte(`{"dateUpdated":"2020-01-01T00:00:00Z"}`))
	defer ts.http.Close()

	client := newRemoteEvalClient(t, ts, WithAttributes(Attributes{"id": "1"}))
	require.NoError(t, client.EnsureLoaded(ctx))

	// A malformed (no "features") response is not cached and does not panic.
	res := client.EvalFeature(ctx, "feat")
	require.Equal(t, UnknownFeatureResultSource, res.Source)
}

func TestRemoteEvalRefetchesAfterTTL(t *testing.T) {
	ts := startServer(http.StatusOK, []byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	defer ts.http.Close()

	client := newRemoteEvalClient(t, ts,
		WithAttributes(Attributes{"id": "1"}),
		WithRemoteEvalTTL(time.Minute),
	)
	base := time.Unix(1000, 0)
	cur := base
	client.data.now = func() time.Time { return cur }

	client.EvalFeature(ctx, "feat")
	require.Equal(t, int32(1), ts.count.Load())

	// Within TTL: no new request.
	cur = base.Add(30 * time.Second)
	client.EvalFeature(ctx, "feat")
	require.Equal(t, int32(1), ts.count.Load())

	// Past TTL: a new request is made.
	cur = base.Add(2 * time.Minute)
	client.EvalFeature(ctx, "feat")
	require.Equal(t, int32(2), ts.count.Load())
}

func TestRemoteEvalRefreshFeaturesBypassesCache(t *testing.T) {
	var value atomic.Value
	value.Store("v1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"features":{"feat":{"defaultValue":"` + value.Load().(string) + `"}}}`))
	}))
	defer srv.Close()

	// TTL 0 never expires, so only an explicit refresh can pick up new values.
	client, err := NewClient(ctx,
		WithHttpClient(srv.Client()), WithApiHost(srv.URL), WithClientKey("k"),
		WithRemoteEval(true), WithAttributes(Attributes{"id": "1"}), WithRemoteEvalTTL(0),
	)
	require.NoError(t, err)
	require.NoError(t, client.EnsureLoaded(ctx))
	require.Equal(t, "v1", client.EvalFeature(ctx, "feat").Value)

	// The server changes; the cached result is still served.
	value.Store("v2")
	require.Equal(t, "v1", client.EvalFeature(ctx, "feat").Value)

	// RefreshFeatures re-fetches the remote evaluation despite the fresh cache.
	require.NoError(t, client.RefreshFeatures(ctx))
	require.Equal(t, "v2", client.EvalFeature(ctx, "feat").Value)
}

func TestRemoteEvalServesStaleOnFailure(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	}))
	defer srv.Close()

	client, err := NewClient(ctx,
		WithHttpClient(srv.Client()), WithApiHost(srv.URL), WithClientKey("k"),
		WithRemoteEval(true), WithAttributes(Attributes{"id": "1"}), WithRemoteEvalTTL(time.Minute),
	)
	require.NoError(t, err)
	base := time.Unix(1000, 0)
	cur := base
	client.data.now = func() time.Time { return cur }

	require.Equal(t, "on", client.EvalFeature(ctx, "feat").Value)

	// Endpoint fails and the entry has expired: the stale value is still served.
	fail.Store(true)
	cur = base.Add(2 * time.Minute)
	require.Equal(t, "on", client.EvalFeature(ctx, "feat").Value)
}

func TestRemoteEvalCacheKeyIncludesAllInputs(t *testing.T) {
	// Same attributes but different forced variations / URL must not reuse a
	// cached result computed for different inputs.
	t.Run("forced variations", func(t *testing.T) {
		ts := startServer(http.StatusOK, []byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
		defer ts.http.Close()

		client := newRemoteEvalClient(t, ts, WithAttributes(Attributes{"id": "1"}))
		client.EvalFeature(ctx, "feat")
		require.Equal(t, int32(1), ts.count.Load())

		forced, err := client.WithForcedVariations(ForcedVariationsMap{"exp": 1})
		require.NoError(t, err)
		forced.EvalFeature(ctx, "feat")
		require.Equal(t, int32(2), ts.count.Load())
	})

	t.Run("url", func(t *testing.T) {
		ts := startServer(http.StatusOK, []byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
		defer ts.http.Close()

		client := newRemoteEvalClient(t, ts, WithAttributes(Attributes{"id": "1"}))
		client.EvalFeature(ctx, "feat")
		require.Equal(t, int32(1), ts.count.Load())

		withURL, err := client.WithUrl("https://example.com/pricing")
		require.NoError(t, err)
		withURL.EvalFeature(ctx, "feat")
		require.Equal(t, int32(2), ts.count.Load())
	})
}

func TestRemoteEvalCacheEviction(t *testing.T) {
	ts := startServer(http.StatusOK, []byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	defer ts.http.Close()

	root := newRemoteEvalClient(t, ts, WithRemoteEvalCacheSize(2))

	eval := func(id string) {
		c, err := root.WithAttributes(Attributes{"id": id})
		require.NoError(t, err)
		c.EvalFeature(ctx, "feat")
	}

	eval("1") // cache: [1]
	eval("2") // cache: [2,1]
	eval("3") // cache: [3,2], evicts 1
	require.Equal(t, int32(3), ts.count.Load())

	// 2 and 3 are still cached (no new request).
	eval("2")
	eval("3")
	require.Equal(t, int32(3), ts.count.Load())

	// 1 was evicted, so it triggers a fresh request.
	eval("1")
	require.Equal(t, int32(4), ts.count.Load())
}

func TestRemoteEvalChildValidation(t *testing.T) {
	// A child that enables remote eval must enforce the same rules as NewClient.
	withKey, err := NewClient(ctx, WithClientKey("k"), WithDecryptionKey("dk"))
	require.NoError(t, err)
	_, err = withKey.WithRemoteEval(true)
	require.ErrorIs(t, err, ErrRemoteEvalDecryptionKey)

	noKey, err := NewClient(ctx)
	require.NoError(t, err)
	_, err = noKey.WithRemoteEval(true)
	require.ErrorIs(t, err, ErrRemoteEvalNoClientKey)
}

func TestRemoteEvalPayloadForcedVariationsNotNull(t *testing.T) {
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"features":{}}`))
	}))
	defer srv.Close()

	client, err := NewClient(ctx,
		WithHttpClient(srv.Client()), WithApiHost(srv.URL), WithClientKey("k"),
		WithRemoteEval(true), WithAttributes(Attributes{"id": "1"}),
	)
	require.NoError(t, err)
	require.NoError(t, client.EnsureLoaded(ctx))

	require.Contains(t, string(body), `"forcedVariations":{}`)
	require.NotContains(t, string(body), `"forcedVariations":null`)
}

// Null attributes, at any depth, must reach the server as JSON null: targeting
// on null would otherwise see an empty object.
func TestRemoteEvalPayloadNullAttributes(t *testing.T) {
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"features":{}}`))
	}))
	defer srv.Close()

	client, err := NewClient(ctx,
		WithHttpClient(srv.Client()), WithApiHost(srv.URL), WithClientKey("k"),
		WithRemoteEval(true), WithAttributes(Attributes{
			"plan": nil,
			"list": []any{nil, "a"},
			"obj":  map[string]any{"k": nil},
		}),
	)
	require.NoError(t, err)
	require.NoError(t, client.EnsureLoaded(ctx))

	var payload struct {
		Attributes map[string]any `json:"attributes"`
	}
	require.NoError(t, json.Unmarshal(body, &payload))
	require.Equal(t, map[string]any{
		"plan": nil,
		"list": []any{nil, "a"},
		"obj":  map[string]any{"k": nil},
	}, payload.Attributes)
}

// A null attribute and an empty object are different evaluation inputs, so
// they must not share a cached result.
func TestRemoteEvalCacheKeyDistinguishesNull(t *testing.T) {
	key := func(attrs Attributes, opts ...ClientOption) string {
		t.Helper()
		client, err := NewClient(ctx, append([]ClientOption{
			WithApiHost("https://proxy.example.com"), WithClientKey("k"),
			WithRemoteEval(true), WithAttributes(attrs),
		}, opts...)...)
		require.NoError(t, err)
		k, err := client.remoteEvalCacheKey()
		require.NoError(t, err)
		return k
	}

	require.NotEqual(t, key(Attributes{"plan": nil}), key(Attributes{"plan": map[string]any{}}))
	// Same with the key narrowed by cacheKeyAttributes.
	narrowed := WithCacheKeyAttributes([]string{"plan"})
	require.NotEqual(t,
		key(Attributes{"plan": nil, "id": "1"}, narrowed),
		key(Attributes{"plan": map[string]any{}, "id": "1"}, narrowed))
}

func TestRemoteEvalConcurrentRefreshNoRace(t *testing.T) {
	ts := startServer(http.StatusOK, []byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	defer ts.http.Close()

	// A tiny TTL forces frequent refreshes; run under -race to catch mutation of
	// a shared cache entry concurrently with readers.
	client := newRemoteEvalClient(t, ts,
		WithAttributes(Attributes{"id": "1"}),
		WithRemoteEvalTTL(time.Millisecond),
	)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				time.Sleep(time.Millisecond)
				require.Equal(t, "on", client.EvalFeature(ctx, "feat").Value)
			}
		}()
	}
	wg.Wait()
}

func TestRemoteEvalSingleFlight(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		time.Sleep(20 * time.Millisecond) // hold the request so others overlap
		_, _ = w.Write([]byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	}))
	defer srv.Close()

	client, err := NewClient(ctx,
		WithHttpClient(srv.Client()), WithApiHost(srv.URL), WithClientKey("k"),
		WithRemoteEval(true), WithAttributes(Attributes{"id": "1"}),
	)
	require.NoError(t, err)

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client.EvalFeature(ctx, "feat")
		}()
	}
	wg.Wait()

	// Concurrent evaluations for the same key coalesce into one remote request.
	require.Equal(t, int32(1), count.Load())
}

func TestRemoteEvalSingleFlightSharesFailure(t *testing.T) {
	// The first request blocks until released, so the other callers are
	// guaranteed to be waiting on it when it fails.
	var count atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		startedOnce.Do(func() { close(started) })
		<-release
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	client := newRemoteEvalClient(t, &testServer{http: srv}, WithAttributes(Attributes{"id": "1"}))

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = client.EnsureLoaded(ctx)
	}()
	<-started
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = client.EnsureLoaded(ctx)
		}()
	}
	time.Sleep(50 * time.Millisecond) // let the waiters queue up
	close(release)
	wg.Wait()

	// Callers that waited on the failed request share its error instead of
	// each retrying in turn.
	require.Equal(t, int32(1), count.Load())
}

func TestRemoteEvalWaiterHonorsContext(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startedOnce.Do(func() { close(started) })
		<-release
		_, _ = w.Write([]byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	}))
	defer srv.Close()
	defer close(release) // runs before srv.Close, unblocking the hung request

	client := newRemoteEvalClient(t, &testServer{http: srv}, WithAttributes(Attributes{"id": "1"}))

	// The first caller hangs on a slow request.
	go func() { _ = client.EnsureLoaded(context.Background()) }()
	<-started

	// A second caller for the same key must give up when its own context ends.
	waitCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.EnsureLoaded(waitCtx) }()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(2 * time.Second):
		t.Fatal("waiter ignored its context and stayed blocked")
	}
}

func TestRemoteEvalUsesFetchedResultDespiteEviction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	}))
	defer srv.Close()

	// A one-entry cache shared by many children with distinct attributes: each
	// child's entry is likely evicted by another child right after it loads.
	client := newRemoteEvalClient(t, &testServer{http: srv}, WithRemoteEvalCacheSize(1))

	var unknown atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		child, err := client.WithAttributes(Attributes{"id": i})
		require.NoError(t, err)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if child.EvalFeature(ctx, "feat").Source == UnknownFeatureResultSource {
					unknown.Add(1)
				}
			}
		}()
	}
	wg.Wait()

	// Every evaluation uses the result it just fetched, even if the shared
	// cache evicted it before the evaluation read it back.
	require.Zero(t, unknown.Load())
}

func TestRemoteEvalFetchTimesOut(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release // the server accepts the request and never answers
	}))
	defer srv.Close()
	defer close(release) // runs before srv.Close, unblocking the hung handler

	client := newRemoteEvalClient(t, &testServer{http: srv},
		WithAttributes(Attributes{"id": "1"}),
		WithRequestTimeout(50*time.Millisecond),
	)

	// A caller without a deadline must still get an error once the fetch
	// timeout elapses, instead of hanging on the silent server.
	done := make(chan error, 1)
	go func() { done <- client.EnsureLoaded(context.Background()) }()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(2 * time.Second):
		t.Fatal("remote-eval fetch ignored its timeout and stayed blocked")
	}
}

func TestRemoteEvalLeaderCancelDoesNotFailWaiters(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startedOnce.Do(func() { close(started) })
		<-release
		_, _ = w.Write([]byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	}))
	defer srv.Close()
	releaseHeld := releaser(release)
	defer releaseHeld() // runs before srv.Close, also when an assertion stops the test early

	client := newRemoteEvalClient(t, &testServer{http: srv}, WithAttributes(Attributes{"id": "1"}))

	// The leader starts the fetch, then a second caller joins it.
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan error, 1)
	go func() { leaderDone <- client.EnsureLoaded(leaderCtx) }()
	<-started
	waiterDone := make(chan error, 1)
	go func() { waiterDone <- client.EnsureLoaded(context.Background()) }()
	time.Sleep(50 * time.Millisecond) // let the waiter join the in-flight fetch

	// The leader's caller gives up: the leader returns promptly...
	cancelLeader()
	select {
	case err := <-leaderDone:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("leader ignored its own context")
	}

	// ...but the shared fetch keeps running for the waiter, which succeeds.
	releaseHeld()
	select {
	case err := <-waiterDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("waiter never received the shared result")
	}
	require.Equal(t, "on", client.EvalFeature(ctx, "feat").Value)
}

func TestRemoteEvalReportsTrackedExperiments(t *testing.T) {
	// Remote eval resolves experiments on the server: the feature arrives as a
	// force rule whose "tracks" carry the assignment the SDK must report (the
	// shape the GrowthBook Proxy returns from /api/eval).
	ts := startServer(http.StatusOK, []byte(`{"features":{"exp-flag":{"defaultValue":0,"rules":[{"force":2,"tracks":[{
		"experiment":{"key":"exp-key","variations":[0,1,2],"hashAttribute":"id","meta":[{"key":"0"},{"key":"1"},{"key":"2","name":"Variation 2"}]},
		"result":{"key":"2","featureId":"exp-flag","inExperiment":true,"hashUsed":true,"variationId":2,"value":2,"hashAttribute":"id","hashValue":"u1","name":"Variation 2"}
	}]}]}}}`))
	defer ts.http.Close()

	type exposure struct {
		experimentKey string
		variationId   int
	}
	var exposures []exposure
	buf := NewTrackingBuffer()
	client := newRemoteEvalClient(t, ts,
		WithAttributes(Attributes{"id": "u1"}),
		WithTrackingBuffer(buf),
		WithExperimentCallback(func(_ context.Context, exp *Experiment, res *ExperimentResult, _ *TrackingUserContext, _ any) {
			exposures = append(exposures, exposure{exp.Key, res.VariationId})
		}),
	)

	res := client.EvalFeature(ctx, "exp-flag")
	require.Equal(t, ForceResultSource, res.Source)

	// The tracked assignment reaches the callback and the tracking buffer.
	require.Equal(t, []exposure{{"exp-key", 2}}, exposures)
	calls := buf.TrackingCalls()
	require.Len(t, calls, 1)
	require.Equal(t, "exp-key", calls[0].Experiment.Key)
	require.Equal(t, 2, calls[0].Result.VariationId)
	require.Equal(t, "u1", calls[0].Result.HashValue)
}

func TestRemoteEvalRefreshDoesNotJoinEarlierLoad(t *testing.T) {
	// The first request (an ordinary load) is held until released; any later
	// request is answered immediately.
	var count atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1) == 1 {
			close(started)
			<-release
		}
		_, _ = w.Write([]byte(`{"features":{"feat":{"defaultValue":"on"}}}`))
	}))
	defer srv.Close()
	defer close(release) // runs before srv.Close, unblocking the held load

	client := newRemoteEvalClient(t, &testServer{http: srv}, WithAttributes(Attributes{"id": "1"}))

	go func() { _ = client.EnsureLoaded(context.Background()) }()
	<-started

	// A refresh issued while that load is in flight must make its own request
	// rather than share the earlier load's outcome, which may predate the
	// refresh or be served from the cache without any request.
	done := make(chan error, 1)
	go func() { done <- client.RefreshFeatures(context.Background()) }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("refresh joined the in-flight load instead of fetching")
	}
	require.Equal(t, int32(2), count.Load())
}

func TestRemoteEvalOlderResponseDoesNotOverwriteRefresh(t *testing.T) {
	// The first request (an ordinary load) is held and answers "old"; the
	// refresh issued meanwhile answers "new" at once.
	var count atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		value := "new"
		if count.Add(1) == 1 {
			close(started)
			<-release
			value = "old"
		}
		_, _ = w.Write([]byte(`{"features":{"feat":{"defaultValue":"` + value + `"}}}`))
	}))
	defer srv.Close()
	releaseHeld := releaser(release)
	defer releaseHeld() // runs before srv.Close, also when an assertion stops the test early

	// TTL 0 never expires, so a stale overwrite would stick for good.
	client := newRemoteEvalClient(t, &testServer{http: srv},
		WithAttributes(Attributes{"id": "1"}), WithRemoteEvalTTL(0))

	loadDone := make(chan struct{})
	go func() {
		defer close(loadDone)
		_ = client.EnsureLoaded(context.Background())
	}()
	<-started

	require.NoError(t, client.RefreshFeatures(ctx))
	require.Equal(t, "new", client.EvalFeature(ctx, "feat").Value)

	// The older load's response arrives last and must not replace the
	// refresh's newer result.
	releaseHeld()
	<-loadDone
	require.Equal(t, "new", client.EvalFeature(ctx, "feat").Value)
}

// trackedExperimentResponse is a remote-eval response whose feature is an
// experiment the server resolved into a force rule carrying its tracks, in
// front of a feature default of 0.
const trackedExperimentResponse = `{"features":{"exp-flag":{"defaultValue":0,"rules":[{"force":2,"tracks":[{
	"experiment":{"key":"exp-key","variations":[0,1,2],"hashAttribute":"id"},
	"result":{"key":"2","featureId":"exp-flag","inExperiment":true,"hashUsed":true,"variationId":2,"value":2,"hashAttribute":"id","hashValue":"u1"}
}]}]}},"dateUpdated":"2026-01-02T00:00:00Z"}`

// remoteEvalRecordingServer answers every remote-eval request with body and
// records the forcedVariations each request sent.
func remoteEvalRecordingServer(t *testing.T, status int, body string) (*testServer, func() []map[string]int) {
	t.Helper()
	var mu sync.Mutex
	var sent []map[string]int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			ForcedVariations map[string]int `json:"forcedVariations"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		sent = append(sent, payload.ForcedVariations)
		mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &testServer{http: srv}, func() []map[string]int {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]int(nil), sent...)
	}
}

func TestRemoteEvalSkipsServerAssignedExperimentsWhenDisabledOrInQAMode(t *testing.T) {
	for name, opt := range map[string]ClientOption{
		"disabled": WithEnabled(false),
		"qa mode":  WithQaMode(true),
	} {
		t.Run(name, func(t *testing.T) {
			ts, _ := remoteEvalRecordingServer(t, http.StatusOK, trackedExperimentResponse)
			buf := NewTrackingBuffer()
			exposures := 0
			client := newRemoteEvalClient(t, ts, opt,
				WithAttributes(Attributes{"id": "u1"}),
				WithTrackingBuffer(buf),
				WithExperimentCallback(func(context.Context, *Experiment, *ExperimentResult, *TrackingUserContext, any) {
					exposures++
				}),
			)

			// Like a local experiment the user is not in: the default, untracked
			res := client.EvalFeature(ctx, "exp-flag")
			require.Equal(t, 0.0, res.Value)
			require.Equal(t, DefaultValueResultSource, res.Source)
			require.Zero(t, exposures)
			require.Empty(t, buf.TrackingCalls())
		})
	}
}

func TestRemoteEvalDisabledChildSkipsTheExperimentFromItsParentsCache(t *testing.T) {
	ts, sent := remoteEvalRecordingServer(t, http.StatusOK, trackedExperimentResponse)
	parent := newRemoteEvalClient(t, ts, WithAttributes(Attributes{"id": "u1"}))
	require.Equal(t, 2.0, parent.EvalFeature(ctx, "exp-flag").Value)

	child, err := parent.WithEnabled(false)
	require.NoError(t, err)
	require.Equal(t, 0.0, child.EvalFeature(ctx, "exp-flag").Value)
	require.Len(t, sent(), 1, "the child reuses the parent's cached result")
}

func TestRemoteEvalSendsForcedVariationsOnlyWhenTheyCanApply(t *testing.T) {
	forced := ForcedVariationsMap{"exp-key": 1}
	cases := []struct {
		name string
		opts []ClientOption
		want map[string]int
	}{
		{"enabled", nil, map[string]int{"exp-key": 1}},
		// runExperiment checks enabled before forced variations
		{"disabled", []ClientOption{WithEnabled(false)}, map[string]int{}},
		// and QA mode after them, so they still apply
		{"qa mode", []ClientOption{WithQaMode(true)}, map[string]int{"exp-key": 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts, sent := remoteEvalRecordingServer(t, http.StatusOK, `{"features":{}}`)
			opts := append([]ClientOption{WithForcedVariations(forced)}, tc.opts...)
			client := newRemoteEvalClient(t, ts, opts...)
			require.NoError(t, client.EnsureLoaded(ctx))
			require.Equal(t, []map[string]int{tc.want}, sent())
		})
	}
}

func TestRemoteEvalRefreshFeaturesReportsToTheRefreshHandler(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		check  func(t *testing.T, r RefreshResult)
	}{
		{"features fetched", http.StatusOK, trackedExperimentResponse, func(t *testing.T, r RefreshResult) {
			require.True(t, r.Updated)
			require.Equal(t, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), r.DateUpdated)
		}},
		{"no features", http.StatusOK, `{}`, func(t *testing.T, r RefreshResult) {
			require.True(t, r.NotModified)
			require.True(t, r.DateUpdated.IsZero())
		}},
		{"request failed", http.StatusInternalServerError, `{}`, func(t *testing.T, r RefreshResult) {
			require.Error(t, r.Error)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts, _ := remoteEvalRecordingServer(t, tc.status, tc.body)
			var results []RefreshResult
			client := newRemoteEvalClient(t, ts, WithFeaturesRefreshHandler(func(_ context.Context, r RefreshResult) {
				results = append(results, r)
			}))

			err := client.RefreshFeatures(ctx)
			require.Equal(t, tc.status != http.StatusOK, err != nil)
			require.Len(t, results, 1)
			require.Equal(t, RefreshSourceManual, results[0].Source)
			tc.check(t, results[0])
		})
	}
}

func TestRemoteEvalLazyLoadsDoNotReportToTheRefreshHandler(t *testing.T) {
	ts, _ := remoteEvalRecordingServer(t, http.StatusOK, trackedExperimentResponse)
	calls := 0
	client := newRemoteEvalClient(t, ts, WithFeaturesRefreshHandler(func(context.Context, RefreshResult) { calls++ }))
	require.NoError(t, client.EnsureLoaded(ctx))
	client.EvalFeature(ctx, "exp-flag")
	require.Zero(t, calls)
}

func TestRemoteEvalRefreshDiscardedForANewerLoadReportsNotModified(t *testing.T) {
	// The first request (the refresh) is held until released; any later
	// request (an ordinary load) is answered at once with newer features.
	var count atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	releaseOnce := releaser(release)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1) == 1 {
			close(started)
			<-release
			_, _ = w.Write([]byte(`{"features":{"feat":{"defaultValue":"older"}},"dateUpdated":"2026-01-01T00:00:00Z"}`))
			return
		}
		_, _ = w.Write([]byte(`{"features":{"feat":{"defaultValue":"newer"}},"dateUpdated":"2026-01-02T00:00:00Z"}`))
	}))
	defer srv.Close()
	defer releaseOnce()

	var results []RefreshResult
	client := newRemoteEvalClient(t, &testServer{http: srv},
		WithAttributes(Attributes{"id": "1"}),
		WithFeaturesRefreshHandler(func(_ context.Context, r RefreshResult) { results = append(results, r) }))

	done := make(chan error, 1)
	go func() { done <- client.RefreshFeatures(context.Background()) }()
	<-started

	// The load starts after the refresh and caches its newer features first
	require.NoError(t, client.EnsureLoaded(ctx))
	require.Equal(t, "newer", client.EvalFeature(ctx, "feat").Value)

	releaseOnce()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		require.Fail(t, "the refresh never finished")
	}

	// The refresh response was discarded: nothing was applied
	require.Equal(t, "newer", client.EvalFeature(ctx, "feat").Value)
	require.Len(t, results, 1)
	require.True(t, results[0].NotModified)
	require.False(t, results[0].Updated)
	require.True(t, results[0].DateUpdated.IsZero())
}

// RunExperiment loads remote features only when the experiment reads one, so
// an inline experiment without prerequisites never waits on the endpoint.
func TestRemoteEvalInlineExperimentLoadsFeaturesOnlyForPrerequisites(t *testing.T) {
	ctx := context.Background()
	experiment := func(t *testing.T, js string) *Experiment {
		var exp Experiment
		require.NoError(t, json.Unmarshal([]byte(js), &exp))
		return &exp
	}

	t.Run("no prerequisites makes no request", func(t *testing.T) {
		ts, sent := remoteEvalRecordingServer(t, http.StatusOK, `{"features":{}}`)
		client := newRemoteEvalClient(t, ts, WithAttributes(Attributes{"id": "u1"}))
		res := client.RunExperiment(ctx, experiment(t, `{"key":"exp","variations":[0,1]}`))
		require.True(t, res.InExperiment)
		require.Empty(t, sent())
	})

	t.Run("a feature prerequisite loads remote features", func(t *testing.T) {
		ts, sent := remoteEvalRecordingServer(t, http.StatusOK, `{"features":{"parent":{"defaultValue":true}}}`)
		client := newRemoteEvalClient(t, ts, WithAttributes(Attributes{"id": "u1"}))
		res := client.RunExperiment(ctx, experiment(t, `{"key":"exp","variations":[0,1],
			"parentConditions":[{"id":"parent","condition":{"value":true}}]}`))
		require.True(t, res.InExperiment)
		require.Len(t, sent(), 1)
	})
}

// Remote group ids set with WithRemoteGroupIds reach the server as
// __gb_remoteGroupIds and key the cache, even with WithCacheKeyAttributes.
func TestRemoteEvalSendsRemoteGroupIds(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var sent []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Attributes map[string]any `json:"attributes"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		sent = append(sent, payload.Attributes)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"features":{}}`))
	}))
	t.Cleanup(srv.Close)

	client := newRemoteEvalClient(t, &testServer{http: srv},
		WithAttributes(Attributes{"id": "u1"}),
		WithCacheKeyAttributes([]string{"id"}))
	inGroup, err := client.WithRemoteGroupIds([]string{"grp_a"})
	require.NoError(t, err)

	require.NoError(t, client.EnsureLoaded(ctx))
	require.NoError(t, inGroup.EnsureLoaded(ctx))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, sent, 2, "the ids must be part of the cache key")
	require.NotContains(t, sent[0], "__gb_remoteGroupIds")
	require.Equal(t, []any{"grp_a"}, sent[1]["__gb_remoteGroupIds"])
	require.Equal(t, "u1", sent[1]["id"])
}

// Remote evaluation loads no interleaving definitions, so Interleave never
// interleaves; it says so once per client family instead of silently.
func TestInterleaveWarnsOnceWithRemoteEval(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"features":{}}`))
	}))
	defer srv.Close()

	var logs bytes.Buffer
	client := newRemoteEvalClient(t, &testServer{http: srv},
		WithAttributes(Attributes{"id": "1"}),
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	child, err := client.WithAttributes(Attributes{"id": "2"})
	require.NoError(t, err)

	for _, c := range []*Client{client, child, client} {
		res, err := Interleave(context.TODO(), c, testInterleaveOptions())
		require.NoError(t, err)
		require.False(t, res.InExperiment)
	}
	require.Equal(t, 1, strings.Count(logs.String(), "Interleave is not supported with remote evaluation"))
}
