package growthbook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const refreshPayload = `{
  "features": {"feature": {"defaultValue": 1}},
  "dateUpdated": "2026-01-01T00:00:00Z"
}`

type refreshRecorder struct {
	mu       sync.Mutex
	calls    int
	lastResp *FeatureApiResponse
}

func (r *refreshRecorder) subscriber() FeatureRefreshSubscriber {
	return func(_ context.Context, resp *FeatureApiResponse) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.calls++
		r.lastResp = resp
	}
}

func (r *refreshRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func TestFeatureRefreshSubscriberIsCalledWhenAPayloadIsApplied(t *testing.T) {
	recorder := &refreshRecorder{}

	client, err := NewClient(ctx)
	require.NoError(t, err)

	unsubscribe := client.SubscribeFeatureRefresh(recorder.subscriber())
	defer unsubscribe()

	require.NoError(t, client.UpdateFromApiResponseJSON(refreshPayload))

	require.Equal(t, 1, recorder.count())
	require.Contains(t, recorder.lastResp.Features, "feature")
}

func TestSeveralFeatureRefreshSubscribersAreAllCalled(t *testing.T) {
	first := &refreshRecorder{}
	second := &refreshRecorder{}

	client, err := NewClient(ctx)
	require.NoError(t, err)

	defer client.SubscribeFeatureRefresh(first.subscriber())()
	defer client.SubscribeFeatureRefresh(second.subscriber())()

	require.NoError(t, client.UpdateFromApiResponseJSON(refreshPayload))

	require.Equal(t, 1, first.count())
	require.Equal(t, 1, second.count(), "every subscriber gets each payload, not just the first registered")
}

func TestUnsubscribingStopsOnlyThatSubscriber(t *testing.T) {
	cancelled := &refreshRecorder{}
	remaining := &refreshRecorder{}

	client, err := NewClient(ctx)
	require.NoError(t, err)

	unsubscribe := client.SubscribeFeatureRefresh(cancelled.subscriber())
	defer client.SubscribeFeatureRefresh(remaining.subscriber())()

	require.NoError(t, client.UpdateFromApiResponseJSON(refreshPayload))
	require.Equal(t, 1, cancelled.count())
	require.Equal(t, 1, remaining.count())

	unsubscribe()

	require.NoError(t, client.UpdateFromApiResponseJSON(`{
    "features": {"feature": {"defaultValue": 2}},
    "dateUpdated": "2026-01-02T00:00:00Z"
  }`))

	require.Equal(t, 1, cancelled.count(), "an unsubscribed function must not be called again")
	require.Equal(t, 2, remaining.count())
}

func TestUnsubscribingTwiceIsHarmless(t *testing.T) {
	client, err := NewClient(ctx)
	require.NoError(t, err)

	unsubscribe := client.SubscribeFeatureRefresh(func(context.Context, *FeatureApiResponse) {})

	unsubscribe()
	require.NotPanics(t, unsubscribe)
}

func TestSubscribingNilIsHarmless(t *testing.T) {
	client, err := NewClient(ctx)
	require.NoError(t, err)

	unsubscribe := client.SubscribeFeatureRefresh(nil)

	require.NotNil(t, unsubscribe)
	require.NotPanics(t, unsubscribe)
	require.NoError(t, client.UpdateFromApiResponseJSON(refreshPayload))
}

func TestAPanickingSubscriberDoesNotStopTheOthers(t *testing.T) {
	survivor := &refreshRecorder{}

	client, err := NewClient(ctx)
	require.NoError(t, err)

	defer client.SubscribeFeatureRefresh(func(context.Context, *FeatureApiResponse) {
		panic("subscriber blew up")
	})()
	defer client.SubscribeFeatureRefresh(survivor.subscriber())()

	require.NotPanics(t, func() {
		require.NoError(t, client.UpdateFromApiResponseJSON(refreshPayload))
	}, "a panicking subscriber must not take down the goroutine that delivered the payload")

	require.Equal(t, 1, survivor.count())
}

func TestFeatureRefreshSubscribersAreNotCalledForAStalePayload(t *testing.T) {
	recorder := &refreshRecorder{}

	client, err := NewClient(ctx)
	require.NoError(t, err)

	defer client.SubscribeFeatureRefresh(recorder.subscriber())()

	require.NoError(t, client.UpdateFromApiResponseJSON(`{
    "features": {"feature": {"defaultValue": 1}},
    "dateUpdated": "2026-01-02T00:00:00Z"
  }`))
	require.Equal(t, 1, recorder.count())

	require.NoError(t, client.UpdateFromApiResponseJSON(refreshPayload))

	require.Equal(t, 1, recorder.count(), "a discarded response changed no features, so there is nothing to report")
}

func TestFeatureRefreshSubscribersAreNotCalledOnMalformedPayload(t *testing.T) {
	recorder := &refreshRecorder{}

	client, err := NewClient(ctx)
	require.NoError(t, err)

	defer client.SubscribeFeatureRefresh(recorder.subscriber())()

	require.Error(t, client.UpdateFromApiResponseJSON(`{ not json`))
	require.Equal(t, 0, recorder.count())
}

func TestFeatureRefreshSubscribersAreNotCalledWhenNothingWasApplied(t *testing.T) {
	cases := map[string]string{
		"only dateUpdated": `{"dateUpdated": "2026-01-02T00:00:00Z"}`,
		"only an undecodable encrypted saved groups section": `{
    "encryptedSavedGroups": "not-a-valid-ciphertext",
    "dateUpdated": "2026-01-02T00:00:00Z"
  }`,
	}

	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			recorder := &refreshRecorder{}

			client, err := NewClient(ctx, WithDecryptionKey("Ns04T5n9+59rl2x3SlNHtQ=="))
			require.NoError(t, err)

			defer client.SubscribeFeatureRefresh(recorder.subscriber())()

			require.NoError(t, client.UpdateFromApiResponseJSON(payload))

			require.Equal(t, 0, recorder.count(), "a response that applied no section changed nothing to report")
		})
	}
}

func TestFeatureRefreshSubscriberSeesTheNewPayloadAlreadyApplied(t *testing.T) {
	var observed FeatureResult
	var client *Client

	client, err := NewClient(ctx)
	require.NoError(t, err)

	defer client.SubscribeFeatureRefresh(func(cbCtx context.Context, _ *FeatureApiResponse) {
		observed = *client.EvalFeature(cbCtx, "feature")
	})()

	require.NoError(t, client.UpdateFromApiResponseJSON(`{
    "features": {"feature": {"defaultValue": 42}},
    "dateUpdated": "2026-01-01T00:00:00Z"
  }`))

	require.EqualValues(t, 42, observed.Value,
		"the payload must be in effect, and the data lock released, before subscribers are told about it")
}

func TestClientWorksWithNoRefreshSubscribers(t *testing.T) {
	client, err := NewClient(ctx)
	require.NoError(t, err)

	require.NoError(t, client.UpdateFromApiResponseJSON(refreshPayload))

	require.EqualValues(t, 1, client.EvalFeature(ctx, "feature").Value)
}

func TestFeatureRefreshSubscribersAreCalledFromThePollingDataSource(t *testing.T) {
	recorder := &refreshRecorder{}

	server := startServer(http.StatusOK, []byte(refreshPayload))
	defer server.http.Close()

	client, err := NewClient(ctx,
		WithApiHost(server.http.URL),
		WithClientKey("test-key"),
		WithPollDataSource(50*time.Millisecond),
	)
	require.NoError(t, err)
	defer func() { _ = client.Close() }()

	defer client.SubscribeFeatureRefresh(recorder.subscriber())()

	// The subscriber is registered after NewClient, so the initial load may already have been
	// delivered without it; a later poll is what it is guaranteed to see.
	require.Eventually(t, func() bool { return recorder.count() >= 1 }, 2*time.Second, 10*time.Millisecond,
		"a payload fetched by the data source has to reach subscribers too, not just a direct update")
}

func TestASubscriberCallingEnsureLoadedOnTheInitialLoadDoesNotDeadlock(t *testing.T) {
	release := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Held until the subscriber is registered, so it is the initial load that reaches it.
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(refreshPayload))
	}))
	defer server.Close()

	client, err := NewClient(ctx,
		WithApiHost(server.URL),
		WithClientKey("test-key"),
		WithPollDataSource(time.Hour),
	)
	require.NoError(t, err)
	defer func() { _ = client.Close() }()

	loaded := make(chan error, 1)

	defer client.SubscribeFeatureRefresh(func(ctx context.Context, _ *FeatureApiResponse) {
		waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		select {
		case loaded <- client.EnsureLoaded(waitCtx):
		default:
		}
	})()

	close(release)

	select {
	case err := <-loaded:
		require.NoError(t, err,
			"startup must be published before the initial-load callback, or a subscriber waiting on it deadlocks")
	case <-time.After(5 * time.Second):
		require.Fail(t, "the initial-load callback never ran")
	}
}

func TestASubscriberMutatingTheResponseCannotChangeEvaluation(t *testing.T) {
	client, err := NewClient(ctx)
	require.NoError(t, err)

	unsubscribe := client.SubscribeFeatureRefresh(func(_ context.Context, resp *FeatureApiResponse) {
		resp.Features["injected"] = &Feature{DefaultValue: "from the subscriber"}
		delete(resp.Features, "feature")
	})
	defer unsubscribe()

	require.NoError(t, client.UpdateFromApiResponseJSON(refreshPayload))

	require.Equal(t, 1.0, client.EvalFeature(ctx, "feature").Value,
		"a subscriber deleting from the response must not remove a feature from the client")
	require.Nil(t, client.EvalFeature(ctx, "injected").Value,
		"nor must it be able to add one")
}

func TestASubscriberMutatingTheResponseCannotReachAnother(t *testing.T) {
	client, err := NewClient(ctx)
	require.NoError(t, err)

	// Subscribers run in no fixed order, so each one checks what it received before deleting it:
	// with a shared response, whichever runs second finds the feature already gone.
	var sawFeature []bool

	for range 2 {
		defer client.SubscribeFeatureRefresh(func(_ context.Context, resp *FeatureApiResponse) {
			_, ok := resp.Features["feature"]
			delete(resp.Features, "feature")
			sawFeature = append(sawFeature, ok)
		})()
	}

	require.NoError(t, client.UpdateFromApiResponseJSON(refreshPayload))

	require.Equal(t, []bool{true, true}, sawFeature,
		"each subscriber gets its own response - one must not be able to rewrite what another sees")
}

// The client stores a normalized copy of the saved groups, so the response's map never backs live
// state; copying it still keeps one subscriber's writes from reaching the next.
func TestASubscriberMutatingSavedGroupsCannotReachAnother(t *testing.T) {
	const payload = `{
    "features": {"feature": {"defaultValue": 1}},
    "savedGroups": {"admins": ["user-1"]},
    "dateUpdated": "2026-01-01T00:00:00Z"
  }`

	client, err := NewClient(ctx)
	require.NoError(t, err)

	var sawGroup []bool

	for range 2 {
		defer client.SubscribeFeatureRefresh(func(_ context.Context, resp *FeatureApiResponse) {
			_, ok := resp.SavedGroups["admins"]
			delete(resp.SavedGroups, "admins")
			sawGroup = append(sawGroup, ok)
		})()
	}

	require.NoError(t, client.UpdateFromApiResponseJSON(payload))

	require.Equal(t, []bool{true, true}, sawGroup,
		"each subscriber gets its own saved groups - one must not be able to rewrite what another sees")
}

func TestASubscriberMutatingContextualBanditsCannotChangeEvaluation(t *testing.T) {
	const payload = `{
    "features": {"feature": {"defaultValue": 1}},
    "contextualBandits": {"cb-1": {"banditVersion": 1, "contexts": []}},
    "dateUpdated": "2026-01-01T00:00:00Z"
  }`

	client, err := NewClient(ctx)
	require.NoError(t, err)

	unsubscribe := client.SubscribeFeatureRefresh(func(_ context.Context, resp *FeatureApiResponse) {
		delete(resp.ContextualBandits, "cb-1")
	})
	defer unsubscribe()

	require.NoError(t, client.UpdateFromApiResponseJSON(payload))

	client.data.mu.RLock()
	defer client.data.mu.RUnlock()
	require.Contains(t, client.data.contextualBandits, "cb-1",
		"a subscriber's delete must not reach the client's contextual bandit definitions")
}

func TestASubscriberMutatingInterleavingsCannotChangeEvaluation(t *testing.T) {
	client, err := NewClient(ctx, withSilentTestLogger())
	require.NoError(t, err)

	unsubscribe := client.SubscribeFeatureRefresh(func(_ context.Context, resp *FeatureApiResponse) {
		delete(resp.Interleavings, "search")
	})
	defer unsubscribe()

	require.NoError(t, client.UpdateFromApiResponseJSON(`{
		"features": `+interleaveFlagJSON+`,
		"interleavings": `+interleaveDefsJSON+`,
		"dateUpdated": "2030-01-01T00:00:00Z"
	}`))

	require.Equal(t, interleaveTestRankers, testRankersForKey(t, client, "search"),
		"a subscriber's delete must not reach the client's interleavings")
}

type refreshCtxKey struct{}

func TestRefreshFeaturesPassesItsContextToSubscribers(t *testing.T) {
	server := startServer(http.StatusOK, []byte(refreshPayload))
	defer server.http.Close()

	client, err := NewClient(ctx,
		WithApiHost(server.http.URL),
		WithClientKey("test-key"),
	)
	require.NoError(t, err)

	var seen any

	defer client.SubscribeFeatureRefresh(func(ctx context.Context, _ *FeatureApiResponse) {
		seen = ctx.Value(refreshCtxKey{})
	})()

	callCtx := context.WithValue(ctx, refreshCtxKey{}, "manual refresh")
	require.NoError(t, client.RefreshFeatures(callCtx))

	require.Equal(t, "manual refresh", seen,
		"a manual refresh has to hand subscribers the caller's context, not a background one")
}

// blockingDataSource holds Start until released, keeping the client in its startup window.
type blockingDataSource struct {
	release chan struct{}
}

func (ds *blockingDataSource) Start(ctx context.Context) error {
	select {
	case <-ds.release:
	case <-ctx.Done():
	}
	return nil
}

func (ds *blockingDataSource) Close() error { return nil }

func TestPayloadsQueuedDuringStartupKeepTheirOwnContents(t *testing.T) {
	ds := &blockingDataSource{release: make(chan struct{})}

	client, err := NewClient(ctx, WithDataSource(ds))
	require.NoError(t, err)
	defer func() { _ = client.Close() }()

	var seen []any
	var mu sync.Mutex

	defer client.SubscribeFeatureRefresh(func(_ context.Context, resp *FeatureApiResponse) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, resp.Features["feature"].DefaultValue)
	})()

	// One response value reused for two updates, both applied while startup is still in progress.
	resp := &FeatureApiResponse{
		Features:    FeatureMap{"feature": {DefaultValue: "first"}},
		DateUpdated: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	require.NoError(t, client.UpdateFromApiResponse(resp))

	resp.Features = FeatureMap{"feature": {DefaultValue: "second"}}
	resp.DateUpdated = resp.DateUpdated.Add(time.Hour)
	require.NoError(t, client.UpdateFromApiResponse(resp))

	close(ds.release)
	require.NoError(t, client.EnsureLoaded(ctx))

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seen) == 2
	}, time.Second, 5*time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []any{"first", "second"}, seen,
		"each queued notification has to carry the payload as it was applied, not the caller's struct as it ended up")
}

// Concurrent updates must reach subscribers in the order they changed the data, so the last
// payload a subscriber sees is the one the client holds - after startup and while it is starting.
func TestConcurrentPayloadsReachSubscribersInTheOrderTheyWereApplied(t *testing.T) {
	for _, starting := range []bool{false, true} {
		name := "after startup"
		if starting {
			name = "during startup"
		}
		t.Run(name, func(t *testing.T) {
			for round := 0; round < 200; round++ {
				var opts []ClientOption
				ds := &blockingDataSource{release: make(chan struct{})}
				if starting {
					opts = append(opts, WithDataSource(ds))
				}
				client, err := NewClient(ctx, opts...)
				require.NoError(t, err)

				var mu sync.Mutex
				var last any
				unsubscribe := client.SubscribeFeatureRefresh(func(_ context.Context, resp *FeatureApiResponse) {
					mu.Lock()
					defer mu.Unlock()
					last = resp.Features["feature"].DefaultValue
				})

				base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
				var wg sync.WaitGroup
				for i := 0; i < 8; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						_ = client.UpdateFromApiResponse(&FeatureApiResponse{
							Features:    FeatureMap{"feature": {DefaultValue: i}},
							DateUpdated: base.Add(time.Duration(i) * time.Minute),
						})
					}()
				}
				wg.Wait()
				if starting {
					close(ds.release)
					require.NoError(t, client.EnsureLoaded(ctx))
				}

				want := client.data.getFeatures()["feature"].DefaultValue
				lastSeen := func() any {
					mu.Lock()
					defer mu.Unlock()
					return last
				}
				require.Eventually(t, func() bool { return lastSeen() == want }, time.Second, time.Millisecond)
				require.Equal(t, want, lastSeen(), "round %d: subscribers must last see the payload the client holds", round)

				unsubscribe()
				_ = client.Close()
			}
		})
	}
}

func payloadAt(dateUpdated string) string {
	return `{"features": {"feature": {"defaultValue": 1}}, "dateUpdated": "` + dateUpdated + `"}`
}

// A subscriber registered while an earlier payload is still waiting in the
// queue (here, behind a subscriber that blocks) must not receive that payload:
// it predates the subscription. Unsubscribing still stops delivery of
// payloads already queued.
func TestSubscribersAreFixedWhenThePayloadIsApplied(t *testing.T) {
	client, err := NewClient(ctx, withSilentTestLogger())
	require.NoError(t, err)

	inFirst := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	defer client.SubscribeFeatureRefresh(func(context.Context, *FeatureApiResponse) {
		once.Do(func() {
			close(inFirst)
			<-release
		})
	})()

	var mu sync.Mutex
	var early, late []time.Time
	record := func(into *[]time.Time) FeatureRefreshSubscriber {
		return func(_ context.Context, resp *FeatureApiResponse) {
			mu.Lock()
			defer mu.Unlock()
			*into = append(*into, resp.DateUpdated)
		}
	}
	unsubscribeEarly := client.SubscribeFeatureRefresh(record(&early))

	// The first payload's delivery blocks in the first subscriber.
	done := make(chan error, 1)
	go func() { done <- client.UpdateFromApiResponseJSON(payloadAt("2030-01-01T00:00:00Z")) }()
	<-inFirst

	// Applied while the queue is busy, so it waits in the queue.
	require.NoError(t, client.UpdateFromApiResponseJSON(payloadAt("2030-01-02T00:00:00Z")))
	defer client.SubscribeFeatureRefresh(record(&late))()
	unsubscribeEarly()
	// Applied after the late subscriber registered.
	require.NoError(t, client.UpdateFromApiResponseJSON(payloadAt("2030-01-03T00:00:00Z")))

	close(release)
	require.NoError(t, <-done)

	mu.Lock()
	defer mu.Unlock()
	day := func(d int) time.Time { return time.Date(2030, 1, d, 0, 0, 0, 0, time.UTC) }
	require.Equal(t, []time.Time{day(1)}, early, "an unsubscribed subscriber gets nothing still queued")
	require.Equal(t, []time.Time{day(3)}, late, "a subscriber gets only payloads applied after it subscribed")
}
