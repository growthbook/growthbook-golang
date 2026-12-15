![GrowthBook Go SDK Hero Image](growthbook-hero-go-sdks.png)

<div align="center">
<h1>GrowthBook Go SDK</h1>

[![Go Report Card](https://goreportcard.com/badge/github.com/growthbook/growthbook-golang)](https://goreportcard.com/report/github.com/growthbook/growthbook-golang)
[![GoDoc](https://pkg.go.dev/badge/github.com/growthbook/growthbook-golang)](https://pkg.go.dev/github.com/growthbook/growthbook-golang)
[![License](https://img.shields.io/github/license/growthbook/growthbook-golang)](https://github.com/growthbook/growthbook-golang/blob/main/LICENSE)
[![Release](https://img.shields.io/github/v/release/growthbook/growthbook-golang)](https://github.com/growthbook/growthbook-golang/releases/latest)

GrowthBook is a modular feature flagging and experimentation platform. You can use GrowthBook for feature flags, running no-code experiments with a visual editor, analyzing experiment results, or any combination of the above.
</div>

## Requirements

- Go version 1.22 or higher (tested with 1.22 and the two Go releases currently supported)

---

## Installation

```bash
go get github.com/growthbook/growthbook-golang
```

---

## Usage

### Quick Start

```go
import (
    "context"
    "log"
    gb "github.com/growthbook/growthbook-golang"
)

// Create a new client instance with a client key and 
// a data source that loads features in the background via SSE stream.
// Pass the client's options to the NewClient function.
client, err := gb.NewClient(
    context.Background(),
    gb.WithClientKey("sdk-XXXX"),
    gb.WithSseDataSource(),
) 
defer client.Close()

if err != nil {
    log.Fatal("Client initialization failed: ", err)
}

// The data source starts asynchronously. Use EnsureLoaded to 
// wait until the client data is initialized for the first time.
if err := client.EnsureLoaded(context.Background()); err != nil {
    log.Fatal("Data loading failed: ", err)
}

// Create a child client with specific attributes.
attrs := gb.Attributes{"id": 100, "user": "user1"}
child, err := client.WithAttributes(attrs)
if err != nil {
    log.Fatal("Child client creation failed: ", err)
}

// Evaluate a text feature
buttonColor := child.EvalFeature(context.Background(), "buy-button-color")
if buttonColor.Value == "blue" {
    // Perform actions for blue button
}

// Evaluate a boolean feature
darkMode := child.EvalFeature(context.Background(), "dark-mode")
if darkMode.On {
    // Enable dark mode
}
```

---

### Client

The client is the core component of the GrowthBook SDK. After installing and importing the SDK, create a single shared instance of `growthbook.Client` using the `growthbook.NewClient` function with a list of options. You can customize the client with options like a custom logger, client key, decryption key, default attributes, or a feature list from JSON. The client is thread-safe and can be safely used from multiple goroutines.

While you can evaluate features directly using the main client instance, it's recommended to create child client instances that include session- or query-specific data. To create a child client with local attributes, call `client.WithAttributes`:

```go
attrs := gb.Attributes{"id": 100, "user": "Bob"}
child, err := client.WithAttributes(attrs)
```

Now, you can evaluate features using the child client:

```go
res := child.EvalFeature(context.Background(), "main-button-color")
```

Additional options, such as `WithLogger`, `WithUrl`, and `WithAttributesOverrides`, can also be used to customize child clients. Since child clients share data with the main client instance, they will automatically receive feature updates.

To stop background updates, call `client.Close()` on the main client instance when it is no longer needed.

Each features API request (polling, `RefreshFeatures` and the initial SSE load) is bounded by a 10s timeout, so a slow or unreachable API can't block startup indefinitely. When a request times out, the client keeps the features it already has, for example from `WithJsonFeatures`. Change the bound with `WithRequestTimeout`, or pass `0` to disable it:

```go
client, err := gb.NewClient(ctx,
    gb.WithClientKey("sdk-abc123"),
    gb.WithPollDataSource(time.Minute),
    gb.WithRequestTimeout(5*time.Second),
)
err = client.EnsureLoaded(ctx) // returns within ~5s even if the API doesn't answer
```

---

### Saved groups and encrypted payloads

The SDK loads saved groups from API responses for feature and experiment
targeting, including prerequisite conditions. `$inGroup` / `$notInGroup` accept
legacy value arrays and v2 list entries, using the condition's attribute.
The top-level `$savedGroup` operator accepts an object reference, such as
`{"$savedGroup":{"id":"beta"}}`, to a v2 list or condition group. A reference
can override a list's attribute with `{"id":"beta","attributeKey":"backup_id"}`;
condition groups ignore valid overrides. Bare-string references and non-string
overrides do not match; unrecognized keys in the reference are ignored.
Nested references are supported. Missing, malformed, unknown, or cyclic
references evaluate to false. Surrounding
boolean operators still apply normally, including `$not`.

When payload encryption is enabled on the SDK connection, configure
`gb.WithDecryptionKey("your-base64-decryption-key")`. The SDK decrypts
`encryptedFeatures` and `encryptedSavedGroups` using that same key. This works
with polling, streaming, manual refresh, and `UpdateFromApiResponseJSON`.

An omitted saved-group section preserves the current definitions; an empty
map clears them. If encrypted saved groups cannot be decrypted or decoded,
the SDK logs a warning and uses any plaintext `savedGroups` in that response,
or retains the previous definitions if none were supplied.

#### Remote saved groups

A **remote** saved group keeps its members outside the payload, for lists too
large to ship (millions of ids). The payload only says which attribute the
group is about, `{"type": "remote", "attributeKey": "account_id"}`, so the SDK
needs the ids of the groups the user is in. Conditions read them as the
`__gb_remoteGroupIds` attribute.

Resolve them per user with `AddRemoteSavedGroups`, which returns a child
client. `RedisResolver` reads the sets GrowthBook's loader writes to Redis
(`SMEMBERS gb:member:<attribute>:<value>`) through a one-method interface, so
the SDK doesn't depend on a Redis client; any `SavedGroupResolver` function
works too. The interface takes every key of a lookup at once: send them in one
pipeline, so a lookup takes one round trip per Redis node. Return an error if
any lookup fails, never an empty set in its place: an empty set lets "not in
group" rules match.

```go
type redisSets struct{ rdb redis.UniversalClient } // github.com/redis/go-redis/v9

func (r redisSets) SMembers(ctx context.Context, keys []string) ([][]string, error) {
	cmds := make([]*redis.StringSliceCmd, len(keys))
	if _, err := r.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for i, key := range keys {
			cmds[i] = p.SMembers(ctx, key)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	sets := make([][]string, len(cmds))
	for i, cmd := range cmds {
		sets[i] = cmd.Val()
	}
	return sets, nil
}

child, err := client.WithAttributes(gb.Attributes{"account_id": "a1"})
child, err = child.AddRemoteSavedGroups(ctx, gb.RedisResolver(redisSets{rdb}))
```

Or set them directly with `client.WithRemoteGroupIds([]string{"grp_vip"})` or
the `gb.WithRemoteGroupIds` option. They win over an attribute of that name,
which also works on its own.

Leave them nil while they are unresolved: rules that use remote groups then
fail, including "not in group" rules, and one warning is logged. An empty
slice means the user is in no group, which is what lets "not in group" rules
match. If the resolver fails, `AddRemoteSavedGroups` returns the client
unchanged with the error, so it stays usable and those rules fail closed. It
looks up again when the payload's remote groups change during a lookup, and
returns `ErrRemoteSavedGroupsChanged` if they change during every attempt.
The ids it returns cover the remote groups it looked up, for the attribute
values it looked them up with: once a refresh changes those groups, or a child
client changes an attribute they use (`WithAttributes`,
`WithAttributeOverrides`), they count as unresolved until you call
`AddRemoteSavedGroups` again. Ids set with `WithRemoteGroupIds` stay as set.

---

### Refreshing features and retries

`RefreshFeatures` fetches the latest payload on demand. To fetch even when the
current features are fresh, and to bypass the ETag and HTTP caches, force it.
The current features stay in use until the new ones are applied. Concurrent
refreshes with the same mode share a single fetch.

```go
if err := client.RefreshFeaturesWithMode(ctx, gb.RefreshForce); err != nil {
    log.Println("Refresh failed: ", err)
}
```

Feature fetches retry network errors and 408, 429 and 5xx responses with
bounded exponential backoff. By default a fetch makes up to five attempts,
waiting 1s, 2s, 4s and 8s between them. Cancelling the context stops the
retries, and so does `client.Close()` while a data source is still on its
first load. Manual refreshes, polling and the first load of the SSE data source
use the policy; SSE reconnects keep their own backoff (see
`WithSseMaxRetryInterval`).

```go
client, err := gb.NewClient(
    context.Background(),
    gb.WithClientKey("sdk-XXXX"),
    gb.WithPollDataSource(time.Minute),
    // Total attempts, delay before the first retry, cap on any delay.
    // MaxAttempts: 1 disables retries.
    gb.WithRetryPolicy(gb.RetryPolicy{
        MaxAttempts:  5,
        InitialDelay: time.Second,
        MaxDelay:     16 * time.Second,
    }),
    // Optional: skip non-forced fetches while the last successful
    // fetch is newer than this. Disabled by default.
    gb.WithBackgroundFetchInterval(10*time.Minute),
)
```

With a refresh handler set (see below), each refresh reports one event after
its retries, and callers sharing a fetch get one event between them. A refresh
skipped because the features are fresh makes no fetch and reports nothing.

---

### Feature Refresh Handler

To observe the feature refresh lifecycle, set a handler with `WithFeaturesRefreshHandler`. It is invoked after every refresh attempt — from the polling and SSE datasources, from a manual `RefreshFeatures` call, and on the initial load. This is useful for emitting metrics on failures, tracking data freshness, or invalidating derived state when features change.

```go
client, err := gb.NewClient(
    context.Background(),
    gb.WithClientKey("sdk-XXXX"),
    gb.WithPollDataSource(60*time.Second),
    gb.WithFeaturesRefreshHandler(func(ctx context.Context, r gb.RefreshResult) {
        switch {
        case r.Error != nil:
            // Refresh failed — emit a metric / alert / fall back.
            metrics.Inc("growthbook.refresh.error")
        case r.NotModified:
            // Nothing was replaced: HTTP 304, or a payload refused as stale.
            metrics.SetLastValidated(r.DateUpdated)
        case r.Updated:
            // New feature definitions were applied — invalidate derived caches.
            myCache.Invalidate()
        }
    }),
)
```

Exactly one of the following describes each event:

| Field | Meaning |
|-------|---------|
| `Updated` | A payload was fetched and applied to at least one section (features, saved groups, contextual bandits, or interleavings) |
| `NotModified` | Nothing was replaced — HTTP 304, a payload refused as older than the current data, or a payload carrying no section to apply. The stored definitions remain in effect |
| `Error` | The refresh attempt failed — network error, non-2xx/304 status, an undecodable response, a features payload that fails to decrypt, or invalid saved groups. Failures to decrypt `encryptedSavedGroups`, `encryptedContextualBandits` or `encryptedInterleavings` are logged and ignored and do not produce `Error`. The plaintext fallback or previous definitions stay in effect, except that a payload with features drops the previous interleavings |
| `Source` | Which mechanism produced the event: `RefreshSourcePoll`, `RefreshSourceSSE`, or `RefreshSourceManual` |
| `DateUpdated` | The `dateUpdated` the client holds after the attempt — never one it refused. The payload's own value when the payload was processed, the currently stored value on a 304 or a stale refusal, and the zero time on `Error` |

A payload that carries nothing to apply — such as an SSE event that omits
`features` — leaves the stored definitions untouched and is reported as
`NotModified`, never as an update.

The handler is shared with child clients — register it once on the root client. Implementations should return quickly and must not block the datasource; any panics are recovered and logged.

The initial-load event is delivered before the client becomes ready — `EnsureLoaded` returns only after the handler does. Do not call `EnsureLoaded` from the handler: startup and the handler would wait on each other.

---

### Tracking

#### Built-in GrowthBook Tracking Plugin

The SDK includes a built-in tracking plugin that automatically sends experiment and feature evaluation events to the GrowthBook warehouse. This is the easiest way to get analytics data flowing without any custom integration.

```go
client, err := gb.NewClient(
    context.Background(),
    gb.WithClientKey("sdk-XXXX"),
    gb.WithSseDataSource(),
    gb.WithGrowthBookTracking(gb.TrackingPluginConfig{
        // Defaults to "https://us-east-1.gb-ingest.com"
        IngestorHost: "https://us-east-1.gb-ingest.com",
    }),
)
defer client.Close() // flushes remaining events
```

The plugin batches events and sends them in the background. Configuration options:

| Option | Default | Description |
|--------|---------|-------------|
| `IngestorHost` | `https://us-east-1.gb-ingest.com` | GrowthBook event ingestor endpoint |
| `BatchSize` | `100` | Max events before auto-flush |
| `BatchTimeout` | `10s` | Max wait time before auto-flush |
| `HTTPClient` | Client's HTTP client | Custom HTTP client for sending events |
| `Logger` | Client's logger | Custom logger for error reporting |
| `DisableFeatureUsageEvents` | `false` | Drop `Feature Evaluated` events; exposures and custom events still sent |

Events tracked automatically (standard GrowthBook event names, shared with
the JS SDK):
- **`Experiment Viewed`** — when a user is bucketed into an experiment
- **`Feature Evaluated`** — every time a feature flag is evaluated

`Feature Evaluated` is much the noisiest of the two. Set
`DisableFeatureUsageEvents: true` to stop sending it while keeping exposures
and custom events. The option only gates what this plugin sends: a
`FeatureUsageCallback` or event logger you registered yourself still fires.
As in the JS SDK, events are matched by name, so a custom event logged as
`Feature Evaluated` is dropped too.

Events are sent in the ingestor's standard `EventPayload` shape (`POST
{IngestorHost}/track?client_key=...` with a JSON array), carrying the
evaluating client's attributes — so exposures from child clients are
attributed to the right user.

If plugin initialization fails (e.g., missing client key), the plugin silently becomes a no-op — it never interferes with SDK evaluation.

#### Custom Events

`client.LogEvent` logs a custom event with arbitrary properties — the Go
equivalent of `logEvent` in the JS SDK and `log_event` in the Python SDK.
With the tracking plugin configured, custom events are batched and sent to
the ingestor alongside the automatic events:

```go
client.LogEvent(ctx, "button_clicked", gb.EventProperties{"button": "buy"})
```

You can also handle events yourself with `WithEventLogger` (with or
without the tracking plugin — like callbacks, both fire independently).
Matching the JS SDK, the event logger receives the built-in
`Experiment Viewed` / `Feature Evaluated` events as well as custom
`LogEvent` events — match on the `gb.EventExperimentViewed` /
`gb.EventFeatureEvaluated` constants to filter:

```go
client, err := gb.NewClient(
    context.Background(),
    gb.WithEventLogger(func(ctx context.Context, eventName string, properties gb.EventProperties, userCtx *gb.EventUserContext) {
        if eventName == gb.EventExperimentViewed || eventName == gb.EventFeatureEvaluated {
            return // only interested in custom events
        }
        // Send to your analytics provider; userCtx carries the evaluating
        // client's attributes and URL.
    }),
)
```

Custom plugins can receive these events too by implementing the optional
`EventLoggerPlugin` interface (`OnEvent`).

#### Custom Tracking via Callbacks

For custom analytics integrations, you can set up two callbacks:

1. **`ExperimentCallback`**: Triggered when a user is included in an
   experiment, with the user context (attributes and URL) the evaluation ran
   with — the equivalent of the JS SDK's `trackingCallback`.
2. **`FeatureUsageCallback`**: Triggered on each feature evaluation.

You can also attach extra data that will be sent with each callback. These callbacks can be set globally via the `NewClient` function using the `WithExperimentCallback` and `WithFeatureUsageCallback` options. Alternatively, you can set them locally when creating child clients using similar methods like `client.WithExperimentCallback`. Extra data is set via the `WithExtraData` option.

```go
client, err := gb.NewClient(
    context.Background(),
    gb.WithClientKey("sdk-XXXX"),
    gb.WithExperimentCallback(func(ctx context.Context, exp *gb.Experiment, result *gb.ExperimentResult, userCtx *gb.TrackingUserContext, extraData any) {
        // Send to your analytics provider
    }),
    gb.WithFeatureUsageCallback(func(ctx context.Context, key string, result *gb.FeatureResult, extraData any) {
        // Track feature usage
    }),
    gb.WithExtraData(myAnalyticsService),
)
```

Callbacks and the tracking plugin can be used together — they operate independently.

#### Deferred Tracking

Sometimes the process evaluating features isn't the right place to send
analytics from. A common example is a remote-evaluation server: it evaluates
features on behalf of client SDKs, and each client should report its own
exposures. Deferred tracking buffers every experiment exposure an evaluation
produces — including passthrough assignments and experiments inside
prerequisite features — so you can read the buffer and forward it, instead of
intercepting callbacks.

Create a `TrackingBuffer` and attach it with `WithTrackingBuffer`. The usual
pattern is one buffer and one child client per user request; the child acts
as the user context, and you hold the buffer handle:

```go
buf := gb.NewTrackingBuffer()
child, _ := client.WithAttributes(gb.Attributes{"id": userID})
child, _ = child.WithTrackingBuffer(buf)

child.EvalFeature(ctx, "feature-a")
child.EvalFeature(ctx, "feature-b")

exposures := buf.TrackingCalls() // []gb.TrackingData
```

`WithDeferredTracking()` is the convenience form — it attaches a fresh
internal buffer, readable through `Client.DeferredTrackingCalls()` and
cleared with `Client.ClearDeferredTrackingCalls()` (both delegate to the
attached buffer, whichever way it was attached).

Good to know:

- The buffer keeps one entry per unique assignment (same user, experiment,
  and variation), in the order they were first seen. Reads return detached
  copies, safe to retain or mutate, and don't drain the buffer; `Clear`
  empties it, including its dedupe memory.
- `TrackingData` marshals to the same JSON shape as the JS SDK's tracking
  data — including the `user` context the evaluation ran with — so a
  forwarded list can be passed directly to a JS client's
  `setDeferredTrackingCalls`.
- Child clients cloned from a client with a buffer share it — the attacher
  chooses the scope. Attaching a different buffer (or nil) detaches the new
  client from the parent's.
- Attaching one buffer to a long-lived shared client also works — the buffer
  is safe for concurrent use and entries carry their user identity — but it
  grows without bound until drained, so prefer one buffer per request. When
  draining a shared buffer in a loop, use `TakeTrackingCalls()` (or
  `Client.TakeDeferredTrackingCalls()`): it returns and empties atomically,
  so an exposure recorded mid-drain is never cleared without being returned.
- Buffering is independent of callbacks and plugins: both always fire. The
  buffer exists to forward exposures to a client SDK that reports them
  *there*; if a server-side callback reports to the same analytics
  destination, that destination sees each exposure twice — route each
  destination through one channel.
- Feature usage is not buffered, only experiment exposures. Usage events
  describe where evaluation happened, and remote-evaluation clients report
  their own; on the server they still reach callbacks and plugins.

#### Custom Plugins

You can implement the `Plugin` interface to create custom tracking or other plugins:

```go
type Plugin interface {
    Init(client *gb.Client) error
    OnExperimentViewed(ctx context.Context, experiment *gb.Experiment, result *gb.ExperimentResult)
    OnFeatureEvaluated(ctx context.Context, featureKey string, result *gb.FeatureResult)
    Close() error
}
```

Register custom plugins using `WithPlugins`:

```go
client, err := gb.NewClient(
    context.Background(),
    gb.WithClientKey("sdk-XXXX"),
    gb.WithPlugins(myCustomPlugin),
)
```

Plugins are shared with child clients. Any panics in plugin methods are recovered and logged — they never interrupt SDK evaluation.

---

### Sticky Bucketing

Sticky Bucketing ensures users see consistent experiment variations across sessions and devices. The SDK provides an in-memory implementation by default, but you can implement your own storage solution.

#### Basic Usage

```go
// Create an in-memory sticky bucket service
service := gb.NewInMemoryStickyBucketService()

// Create a client with sticky bucketing
client, err := gb.NewClient(
    context.Background(),
    gb.WithClientKey("sdk-XXXX"),
    gb.WithStickyBucketService(service),
)

// Run an experiment with sticky bucketing
exp := &gb.Experiment{
    Key:        "my-experiment",
    Variations: []gb.FeatureValue{"control", "treatment"},
    Meta: []gb.VariationMeta{
        {Key: "0"}, // Use numeric keys to match variation IDs
        {Key: "1"},
    },
    BucketVersion:    1,
    MinBucketVersion: 0,
}

result := client.RunExperiment(context.Background(), exp)
```

#### Custom Implementation

Implement the `StickyBucketService` interface for custom storage:

#### Concurrency & Caching

- The in-memory service implementation is thread-safe using `sync.RWMutex`
- Assignments are cached per client to reduce storage calls; the cache is
  shared between a client and its child clients (created via `With*` methods)
  and is bounded (LRU, 10,000 docs by default — tune or remove the bound with
  `WithStickyBucketCacheSize`)
- Within a client and its children, concurrent reads and saves of the same
  user's assignment doc are serialized, so parallel evaluations merge
  assignments instead of overwriting each other
- **Scope of the guarantee:** independently constructed clients — or separate
  processes — sharing one `StickyBucketService` are not serialized against
  each other. `SaveAssignments` writes whole documents last-write-wins, so
  truly concurrent saves for the same user from different clients can drop
  an assignment. If that matters for your deployment, make your service's
  `SaveAssignments` merge atomically in the backend (e.g. a Redis hash or a
  transactional upsert)

For more details, see the [official documentation](https://docs.growthbook.io/app/sticky-bucketing).

### Contextual Bandits

GrowthBook contextual bandits (an Enterprise feature) learn per-segment
variation weights server-side — the SDK evaluates no model. A bandit rule
references a set of targeting contexts ("leaves"); the SDK routes the user to
the first leaf whose condition matches and buckets with that leaf's weights.
Definitions arrive in the SDK payload alongside features (encrypted payloads
supported), so no extra configuration is needed. For manual setups there are
`WithContextualBandits(...)` at construction and `SetContextualBandits(...)`
at runtime.

```go
res := client.EvalFeature(ctx, "my-bandit-feature")
r := res.ExperimentResult
// r.LeafId, r.VariationWeights, r.BanditVersion — log these with the
// exposure so the bandit keeps learning.
```

Good to know:

- `ExperimentResult` carries `LeafId`, `VariationWeights`, and
  `BanditVersion` only for real hashed assignments (never for forced
  variations, QA mode, or sticky-bucketed users). Log them in your tracking
  callback — the bandit reweights outcomes by these propensities.
- Weights change as the bandit learns, so a user may be re-bucketed between
  payload refreshes. That is by design: GrowthBook disables sticky bucketing
  on bandit rules and attributes each user to their first exposure at
  analysis time.
- Bandit rules carry their variations under `contextualVariations`, so older
  SDK versions without bandit support skip the rule and serve the feature's
  default value.
- Malformed bandit data degrades safely — fallback leaf `-1` with the rule's
  aggregate weights — and never blocks the feature update it arrived with.
- Deferred tracking forwards bandit attribution too: buffered `TrackingData`
  carries the same fields.

---

### Interleaving

Interleaving experiments (an Enterprise feature, in private beta) compare two
rankers, e.g. two search or recommendation algorithms. Instead of splitting
users between them, `Interleave` merges both rankers' lists into one with
team-draft interleaving every time a list is shown, and reports which ranker
contributed each item. Definitions arrive in the SDK payload alongside
features (encrypted payloads supported).

```go
type RankerConfig struct {
	AlgorithmVersion string `json:"algorithmVersion"`
}

type Product struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

user, _ := client.WithAttributes(gb.Attributes{"id": userID})
res, err := gb.Interleave(ctx, user, gb.InterleaveOptions[Product, RankerConfig]{
	Key: "search-ranking",
	// Called once per ranker with its config from GrowthBook
	GetList: func(ctx context.Context, config RankerConfig) ([]Product, error) {
		return rankingService.Rank(ctx, query, config)
	},
	// What GetList gets while the experiment isn't running
	FallbackConfig: RankerConfig{AlgorithmVersion: "v1"},
})
if err != nil {
	return err // the list to serve couldn't be fetched
}
// Show res.Result in order

// On a click, or any other engagement with an item of the list
user.LogEvent(ctx, "Product Clicked", res.EventProperties(product.ID))
```

That is all it takes with the [tracking plugin](#tracking) or an event logger
installed: exposures are reported through it as `gb.EventInterleaveExposure`,
and `EventProperties` carries the ids the analysis joins engagement on.

The options you can add:

| Option | Default | Use it to |
| --- | --- | --- |
| `RankingID` | a random UUID | Keep one id per query and reuse it across pages: the same payload and `RankingID` always give the same order |
| `GetItemID` | the item itself for strings and integers; for structs, the field tagged `json:"id"`, or else named `ID` | Name the id yourself, e.g. `func(p Product) string { return p.SKU }` |
| `MaxItems` | no cap | Draft only the first page of long lists |
| `Disabled` | `false` | Skip interleaving for one call, e.g. when the user picked a sort order |

To send exposures to your own warehouse, set a callback on the client:

```go
client, _ := gb.NewClient(ctx,
	gb.WithClientKey("sdk-abc123"),
	gb.WithInterleaveExposureCallback(func(ctx context.Context, e *gb.InterleaveExposure, _ any) {
		// e.ExperimentID, e.RankingID, e.HashValue and e.Items as one JSON array
	}),
)
```

Good to know:

- A list is only interleaved (`res.InExperiment`) when the experiment is
  running and targets the user. Otherwise the first ranker's list is served,
  or `FallbackConfig`'s when the experiment is not in the payload, and no
  exposure is reported. `res.Reason` says why, e.g.
  `gb.InterleaveReasonNoExperiment` for a mistyped key or a payload that
  hasn't loaded, and `gb.InterleaveReasonNoHashAttribute` for a client
  without the user's attributes.
- `FallbackConfig` left unset is the zero value of your config type, so set
  it unless `GetList` ranks sensibly with an empty config.
- Exposures are reported once per interleaved call, with no deduplication.
  With no event logger, tracking plugin or callback to take them, the client
  logs a warning once.
- `GetList` runs for both rankers at the same time, on two goroutines, so
  anything it shares between the two calls must be safe for concurrent use.
  `Interleave` waits for both, so a slow ranker slows the request: have
  `GetList` honor `ctx` and bound it with a timeout.
- If the second ranker fails or panics, the first one's list is served; if
  the first fails or panics, `Interleave` returns an error.
- Every item needs an id. With no `GetItemID` and an item type that has no
  id field, `Interleave` returns `gb.ErrInterleaveItemID`.
- Don't re-sort or filter `res.Result`: the analysis only compares items
  that both rankers competed for.
- `Interleave` is safe for concurrent use. `GetList`, `GetItemID` and the
  exposure callback are called concurrently when it is.

#### Pre-computing rankings

A background job can pre-compute rankings for rankers that are too slow for
the request path, since the experiments are in the SDK payload.

`gb.InterleaveRankers[C](client)` returns the rankers of every interleaving
experiment, keyed by experiment key, with the control ranker first.
`gb.InterleaveRankersForKey[C](client, key)` returns them for one experiment.
Each ranker has a `Key` (the variation reported on exposures) and a `Config`
already decoded into `C`, the same config type you give `Interleave`. Neither
evaluates a user or reports an exposure.

```go
type RankerConfig struct {
    AlgorithmVersion string `json:"algorithmVersion"`
}

// Key the cache by the config, so an edited config is a miss
func cacheKey(userID string, config RankerConfig) string {
    return userID + ":" + config.AlgorithmVersion
}

// Background job: warm the cache for every ranker that could be served
experiments, err := gb.InterleaveRankers[RankerConfig](client)
if err != nil {
    log.Print(err) // names the experiments whose config doesn't fit RankerConfig
}
for _, rankers := range experiments {
    for _, ranker := range rankers {
        lists, err := rankingService.RankBatch(ctx, userIDs, ranker.Config)
        if err != nil {
            return err
        }
        for userID, list := range lists {
            rankingCache.Set(cacheKey(userID, ranker.Config), list)
        }
    }
}

// Request time: read the cache, and rank on a miss
func getList(ctx context.Context, userID string, config RankerConfig) ([]Product, error) {
    if list, ok := rankingCache.Get(cacheKey(userID, config)); ok {
        return list, nil
    }
    return rankingService.Rank(ctx, userID, config)
}
```

Good to know:

- The server sends interleavings only to SDK connections whose SDK version
  supports them. Without that, both functions return nothing.
- Targeting is not evaluated. You get every ranker that could be served to
  someone, which is what a batch job needs, not what one user gets.
- Always fall back to the ranker on a cache miss. A config can change the
  moment someone edits the experiment.
- Both read the SDK payload, so call them after it has loaded. A client with
  a data source can wait for it with `client.EnsureLoaded(ctx)`. A stopped or
  archived experiment leaves the payload and stops being returned.
- An experiment is skipped when it doesn't have exactly two rankers, or when
  its `$interleave:` feature isn't in the payload.
- An experiment whose config doesn't decode into `C` is left out of
  `InterleaveRankers` and named in the error; the others are still returned.
  Use `InterleaveRankersForKey` when experiments have different config types.
- Configs are decoded from the payload's JSON straight into `C`, so nothing
  is lost on the way, e.g. the digits of a 64-bit id in an `int64` field.

---

### Reducing payloads for client SDKs

When a server bootstraps a client SDK, it can send a smaller payload that
evaluates the same for that user. `ReducePayload` drops rules and conditions
already decided by the attributes the server knows, and can filter features
and auto experiments by project, tag, or custom field (when the SDK
Connection includes that metadata).

```go
client, _ := gb.NewClient(ctx,
	gb.WithClientKey("sdk-abc123"),
	gb.WithAttributes(gb.Attributes{"id": "123"}),
)
// Load the payload first, here with a one-off fetch. A client with a data
// source can wait for it with client.EnsureLoaded(ctx) instead.
if err := client.RefreshFeatures(ctx); err != nil {
	log.Fatal(err)
}
// The client's current payload, reduced for its attributes
bootstrap, err := client.ReducePayload(gb.ReducePayloadOptions{
	Include: gb.PayloadFilters{Projects: []string{"mobile"}},
})
```

The package-level `gb.ReducePayload(payload, attributes, opts)` reduces a
decrypted payload you already have, and `gb.PruneCondition` partially
evaluates a single condition.

## Documentation

- [Usage Guide](https://docs.growthbook.io/lib/go)
- [GoDoc](https://pkg.go.dev/github.com/growthbook/growthbook-golang)

---
