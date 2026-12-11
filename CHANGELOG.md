# Changelog

All notable changes to this project will be documented in this file.

## [0.9.0](https://github.com/growthbook/growthbook-golang/compare/v0.8.0...v0.9.0) (2026-12-11)

### Features

* add Interleave for team-draft interleaving experiments ([#124](https://github.com/growthbook/growthbook-golang/issues/124)) ([4701fc5](https://github.com/growthbook/growthbook-golang/commit/4701fc531a0621435cf20308ce5ae5718bb2df32))
* add InterleaveRankers accessors for pre-computing rankings ([#118](https://github.com/growthbook/growthbook-golang/issues/118)) ([46467c0](https://github.com/growthbook/growthbook-golang/commit/46467c04c7f895d22bd33598d0051b4b3dda853c))
* add WithRequestTimeout to bound features API requests ([#120](https://github.com/growthbook/growthbook-golang/issues/120)) ([71453bc](https://github.com/growthbook/growthbook-golang/commit/71453bce27eb3fa9f5be5500bc6ae3b7b2f2b61c))
* **tracking:** add `DisableFeatureUsageEvents` to stop sending Feature Evaluated events ([#115](https://github.com/growthbook/growthbook-golang/issues/115)) ([c419c21](https://github.com/growthbook/growthbook-golang/commit/c419c21e218900bfb3b315d41abe0a235837db40))
* add `WithRequestTimeout` to bound features API requests ([#120](https://github.com/growthbook/growthbook-golang/issues/120))

### ⚠ Behavior changes

* Features API requests now time out after 10 seconds; they were unbounded. On timeout the client keeps the features it already has. Change it with `WithRequestTimeout(d)`, or pass `0` for the old behavior ([#120](https://github.com/growthbook/growthbook-golang/issues/120))

### Bug Fixes

* `json.Number` attributes are now evaluated as numbers in targeting conditions. Integers too large for a `float64` stay strings, so they hash and export unrounded ([#122](https://github.com/growthbook/growthbook-golang/issues/122)) ([c73051a](https://github.com/growthbook/growthbook-golang/commit/c73051a4a21789dfafe32707a1366ffd8efc59cf))
* A payload older than the one the client holds is no longer applied when two updates race ([#119](https://github.com/growthbook/growthbook-golang/issues/119)) ([11b821f](https://github.com/growthbook/growthbook-golang/commit/11b821f69bfe8863e8b246c0ce5478b46b1e7b78))
* **tracking:** default ingestor host to `us-east-1.gb-ingest.com` ([#117](https://github.com/growthbook/growthbook-golang/issues/117)) ([839f484](https://github.com/growthbook/growthbook-golang/commit/839f484b3d568315d34708f789cdcabbd3fe809c))

## [0.8.0](https://github.com/growthbook/growthbook-golang/compare/v0.7.0...v0.8.0) (2026-11-20)


### Features

* add FeaturesRefreshHandler for refresh lifecycle observability ([#71](https://github.com/growthbook/growthbook-golang/issues/71)) ([69af82f](https://github.com/growthbook/growthbook-golang/commit/69af82f30d71114f57e2ea86edb7c434cbe923c3))
* add remote saved groups (savedGroupReferencesRemote) ([#111](https://github.com/growthbook/growthbook-golang/issues/111)) ([bfe3778](https://github.com/growthbook/growthbook-golang/commit/bfe3778ae1824dc07e0a763c35537a22545e3f9c))


### Performance Improvements

* cut evaluation allocations, speed up legacy string groups and version padding ([#114](https://github.com/growthbook/growthbook-golang/issues/114)) ([3e99e8c](https://github.com/growthbook/growthbook-golang/commit/3e99e8c43e0f236eb38aa101ad91d5e3b134b1fd))

## [0.7.0](https://github.com/growthbook/growthbook-golang/compare/v0.6.0...v0.7.0) (2026-10-30)


### ⚠ BREAKING CHANGES

* Targeting conditions are strict about types: values are no longer converted between types, negated operators always give the opposite result of their positive form, booleans are not ordered, and version operators need two strings or two numbers. Conditions that use an operator or saved group type the SDK does not support always fail, even under $not or $nor. Only strings and numbers can be hash attributes; other values (booleans, arrays, objects, 0 and "") count as missing. Percentage rollouts no longer include one extra hash bucket. Hashing uses UTF-16 code units, like the JavaScript SDK, which changes bucketing only for ids and experiment or feature keys that contain non-ASCII characters (such as é, CJK or emoji); ASCII ids and keys are unaffected.

### Features

* add ReducePayload, Client.ReducePayload and PruneCondition to shrink a payload to what one user needs ([bd5eff2](https://github.com/growthbook/growthbook-golang/commit/bd5eff2e0444359425c4ca1e52226e6a12edf331))
* align with spec 0.12.0 (strict types, condition edge cases, bucketing, payload reduction) ([#106](https://github.com/growthbook/growthbook-golang/issues/106)) ([bd5eff2](https://github.com/growthbook/growthbook-golang/commit/bd5eff2e0444359425c4ca1e52226e6a12edf331))


### Bug Fixes

* prevent FMA fusion in getBucketRanges ([#103](https://github.com/growthbook/growthbook-golang/issues/103)) ([0793fae](https://github.com/growthbook/growthbook-golang/commit/0793faef39175d8c349f96562e3ea5ab500d5fd4))

### Details

- **Changed (breaking, targeting compatibility):** condition operators use
  strict types, matching the JS SDK 2.0.0 and spec 0.10.0. An attribute whose
  type differs from the condition's fails the positive operator and matches
  its negation; there is no coercion, so `"10"` does not equal `10`, `0` does
  not match null or missing, and `false` does not match `""`. Two strings
  compare as text (`"10" < "9"`). `$gt`/`$gte`/`$lt`/`$lte` fail on booleans
  and on missing attributes. Version operators need both sides to be strings
  or both numbers; otherwise only `$vne` matches. `$exists` and `$type` are
  unchanged. Existing rules relying on coercion can target different users
  after upgrading.
- **Changed (spec 0.11.0, JS #7346):** a condition that depends on an operator
  or saved group type this SDK doesn't support now fails even under `$not` or
  `$nor`, including `$inGroup`/`$notInGroup` on such a group. Before, the
  unsupported part counted as false, so negating it matched everyone.
  `$elemMatch` with `$or`, `$and`, `$nor` or `$savedGroup` tests each
  element's fields, and skips only null elements.
- **Fixed:** a malformed condition (for example `{"$not": null}`) on a
  prerequisite, rule or experiment no longer fails to load the whole features
  payload. As in the JS SDK, where it throws, a malformed part fails the
  condition only when evaluation reaches it, so `{"$or": [{"id": "123"},
  {"$not": null}]}` still matches id 123, and it can't be negated into a
  match. A contextual bandit context whose condition reaches a malformed part
  falls back to the default weights.
- **Changed (breaking, bucketing; spec 0.11.1, JS #7425):** a percentage
  rollout includes a user only when their hash is below the coverage
  (`n < coverage`). Before, `n <= coverage` included one extra hash bucket, so
  a coverage of k/10000 included k+1 buckets. Existing partial rollouts whose
  coverage is exactly a bucket value lose that bucket.
- **Added (spec 0.11.0, JS #7238):** `ReducePayload`, `Client.ReducePayload`
  and `PruneCondition` shrink a payload for a user whose attributes are only
  partly known, e.g. on a server bootstrapping a client SDK. They prune
  decided conditions, filter by project, tag or custom field, and drop the
  saved groups and contextual bandits nothing references any more. The client
  keeps the decrypted payload JSON it loads to support this, in step with what
  evaluation uses: a section an update clears or ignores is cleared or ignored
  there too, and saved groups and contextual bandits set in Go code
  (`WithSavedGroups`, `WithContextualBandits`, `SetContextualBandits`) are
  part of the reduced payload.
- **Fixed (spec 0.11.3, JS #7452):** `ReducePayload` keeps a condition saved
  group as written when `$elemMatch` or a prerequisite references it, since
  those evaluate it against an item or the parent's value rather than the
  user, along with the groups it references and any group on a reference
  cycle. An auto experiment keeps its forced variation when its condition can
  never pass, since a sticky bucketed user skips the condition. A contextual
  bandit definition that isn't an object is kept as it is.
- **Changed (breaking, bucketing; spec 0.12.0, JS #7507):** hashing runs
  FNV-1a over UTF-16 code units, like JS, instead of UTF-8 bytes. Bucketing
  changes only when the hashed value or seed contains non-ASCII characters.
- **Changed (breaking, bucketing; spec 0.12.0, JS #7507):** only a non-empty
  string or a finite, non-zero number is a hash attribute. `true`, arrays and
  objects now count as missing, like `false`, `0`, `""` and null: the
  fallback attribute is used where one applies, otherwise the user is not in
  the experiment or rollout. Before, they were hashed.
- **Fixed (spec 0.12.0):** `$type: "undefined"` or an unknown type name no
  longer matches a missing or null attribute, and strings order by UTF-16
  code units in `$lt`/`$gt`/`$lte`/`$gte`, as in JS.
- Conformance corpus synced to spec 0.12.0.

## [v0.6.0](https://pkg.go.dev/github.com/growthbook/growthbook-golang@v0.6.0) - 2026-10-05

- **Added: saved-group references v2** (JS parity): `$savedGroup` supports
  list and condition groups, nested references, and list attribute overrides.
  Cycle detection prevents recursive references from looping indefinitely.
  Legacy saved-group arrays remain supported.
- **Added:** `encryptedSavedGroups` payloads are decrypted with
  `WithDecryptionKey` across polling, streaming, and manual updates. Decode
  failures log an error and use plaintext fallback or previously loaded groups
  without blocking feature updates.
- **Changed (targeting compatibility):** dotted paths now use the same resolver
  for ordinary conditions, `$inGroup`, and `$savedGroup`, matching JS. Array
  indexes and `length` are supported; a scalar encountered before the end of a
  path resolves to null instead of that scalar. For example, `profile.id` is
  missing when `profile` is a string. Existing rules relying on the previous
  behavior can target different users after upgrading.
- **Changed:** `$inGroup` and `$notInGroup` accept v2 list groups and use `$in`
  membership semantics, including intersection with array-valued attributes.
  Both operators return false for malformed or non-list group definitions.
- **Fixed:** invalid ciphertext lengths return
  `ErrCryptoInvalidCiphertextLength` instead of reaching the AES decrypter;
  non-block-aligned ciphertext no longer panics.
- **Fixed:** comparing objects with different keys returns false instead of
  panicking when the objects have the same number of keys.

## [v0.5.1](https://pkg.go.dev/github.com/growthbook/growthbook-golang@v0.5.1) - 2026-09-10

- **Fixed:** `EvalFeature` no longer JSON-encodes every evaluated feature
  value (the requested key and each prerequisite parent) on every call once
  any tracking consumer is attached. Feature-usage bookkeeping is skipped
  entirely when only exposure consumers (`ExperimentCallback`,
  `TrackingBuffer`) are present, and when a `FeatureUsageCallback`, plugin
  or event logger is present a value is encoded only if its key repeats
  within the evaluation. Object-valued features were paying a `json.Marshal`
  per evaluation; what is reported to callbacks, plugins and the event
  logger is unchanged.

## [v0.5.0](https://pkg.go.dev/github.com/growthbook/growthbook-golang@v0.5.0) - 2026-09-08

- **Added: contextual bandit support** (JS parity): feature rules carrying a
  `contextualBanditRef` now evaluate using the per-context variation weights
  from the payload's `contextualBandits` definitions (encrypted payloads
  supported, plus a `WithContextualBandits` option, `SetContextualBandits`
  for runtime setup, and strict `ParseContextualBandits` for validating
  manually supplied blobs). The first context whose condition matches the
  user supplies the weights; with no match, the rule's aggregate weights
  apply under a fallback leaf. Assignments carry `leafId`,
  `variationWeights`, and `banditVersion` on `ExperimentResult` — and on
  forwarded deferred-tracking data. Definitions decode leniently and never
  block the feature update they arrived with; malformed pieces degrade at
  evaluation time instead (see the divergences entry below). Previously
  bandit rules were skipped and served the next rule or the default value.
- **Added:** `TrackingBuffer` is now an exported, caller-owned type:
  `NewTrackingBuffer()` creates one, `WithTrackingBuffer(buf)` (option and
  child-client method) attaches it, `TrackingCalls()` reads detached copies
  without draining, `TakeTrackingCalls()` atomically drains (returns and
  empties in one step, so concurrent exposures are never cleared without
  being returned), and `Clear()` empties it. Attach one buffer per request
  or user scope; clones of a client share its attached buffer by design.
  `WithDeferredTracking()` remains supported as the convenience form
  (`WithTrackingBuffer(NewTrackingBuffer())`), and
  `Client.DeferredTrackingCalls()` / `ClearDeferredTrackingCalls()` delegate
  to the attached buffer either way. Nothing breaks: existing code compiles
  and behaves identically.
- **Fixed:** partial payload updates apply instead of being dropped or
  destructive. A payload carrying only `contextualBandits` used to clear
  `features` and `savedGroups`; every section now follows the same rule —
  absent preserves the previous data, explicit empty clears it (Python
  `set_payload` parity). `RefreshFeatures` and the polling/SSE datasources
  used to skip responses without a features section entirely; they now apply
  partial responses too, skipping only genuine 304 no-update responses.
- **Fixed:** tracking snapshots are taken before subscribers are notified,
  and snapshot copies detach the assignment's weights, ranges, and bandit
  metadata — a subscriber or callback mutating the experiment or result it
  receives can no longer alter what the tracking pipeline reports.
- **Fixed:** exposure deduplication now uses a field-wise comparable key
  instead of a NUL-delimited string, so two distinct exposures whose
  attribute values contain the delimiter byte can no longer collide (a
  collision silently dropped the second exposure from the deferred buffer).
- **Fixed:** the GrowthBook tracking plugin now speaks the ingestor's actual
  wire protocol: `POST {host}/track?client_key=...` with a bare JSON array of
  `EventPayload` objects, and built-in events use the standard
  `"Experiment Viewed"` / `"Feature Evaluated"` names and property shapes
  shared with the JS SDK (previously: a bespoke `{client_key, events}`
  envelope POSTed to a `/events` endpoint the ingestor does not serve).
  Events sent by earlier versions were never ingested, so there is no data
  migration — warehouse tracking simply starts working.
- **Bugfix (JS parity):** a feature rule of `{"force": null}` now serves
  `null` with source `force`, as the JS SDK does. Previously a null force
  was indistinguishable from an absent one, so the rule was skipped and the
  next rule or default value was served. Decoding JSON into a reused
  `FeatureRule` now replaces it wholesale instead of merging with previous
  contents.
- **Fixed:** conditions now retain their parsed content and marshal back to
  JSON instead of collapsing to `{}`, so feature and experiment JSON — the
  deferred-tracking deep copies included — round-trips with targeting
  conditions intact.
- **Fixed:** an experiment with an empty variations list (a bare
  `RunExperiment` call or a rule serving zero variations) no longer panics
  indexing the variations slice; it degrades to a not-in-experiment result.
- **Fixed:** a negative experiment `bucketVersion` saved sticky assignments
  under a different key than reads looked up (`exp__-1` vs `exp__0`), so the
  saved assignment was never found again. Keys now normalize negative
  versions to 0 in one place, for reads and saves alike.
- **Changed:** built-in experiment/feature events now flow through the
  event-logger channel, matching the JS SDK: callbacks registered with
  `WithEventLogger` and plugins implementing `EventLoggerPlugin` receive
  `"Experiment Viewed"` and `"Feature Evaluated"` events — with the
  evaluating client's attributes and URL — in addition to custom `LogEvent`
  events. Match on the new `EventExperimentViewed` / `EventFeatureEvaluated`
  constants to filter them. Built-in events cover everything the tracking
  pipeline records, including passthrough and prerequisite exposures.
  `GrowthBookTrackingPlugin.OnExperimentViewed` / `OnFeatureEvaluated` are
  now no-ops; the plugin receives built-in events via `OnEvent`, which is
  how they gain the user attributes the ingestor payload requires.
- **Changed:** numeric and boolean identifier attributes (`id`, `user_id`,
  `device_id`, `anonymous_id`, `page_id`, `session_id`) are stringified into
  the event payload's id fields instead of being emitted as null. The JS
  plugin nulls non-string identifiers, but Go attributes commonly carry
  numeric ids and the SDK already stringifies them for hashing — a
  deliberate divergence so events stay attributable.
- **Perf:** steady-state evaluations no longer call the sticky bucket
  service: when the client's assignment cache already holds the exact
  assignment for the primary hash attribute, the save short-circuits before
  taking the per-document lock and re-reading the service. Previously every
  in-experiment evaluation performed one `GetAssignments` round-trip under
  the doc lock just to discover nothing changed — JS and Python answer this
  from memory. Fallback-to-primary doc upgrades are unaffected (the check is
  against the primary doc only).
- **Deprecated:** `TrackingData.DedupeKey()`. It is informational only — the
  SDK no longer dedupes on its string encoding — and it keeps the collision
  behavior described above.
- Deliberate divergences from the JS SDK (shared with the Python SDK), all
  in favor of truthful bandit exposures:
  - Sticky-bucketed assignments on bandit rules carry no bandit attribution:
    the leaf weights did not produce the assignment. GrowthBook disables
    sticky bucketing on bandit rules server-side, so served payloads never
    hit this path.
  - Weight vectors are validated strictly (right length, finite,
    non-negative, summing to ~1) and fall back to equal weights everywhere,
    where the JS SDK checks only length and sum and buckets on the inverted
    ranges a vector like `[1.2, -0.2]` produces.
  - A matched leaf with a junk `leafId` or unusable weights demotes to the
    fallback leaf (-1) with the rule's aggregate weights, rather than
    repairing the weights while keeping the leaf's identity — reported
    propensities always describe the vector bucketing used.
  - A type-malformed context aborts leaf selection (later leaves are not
    consulted): evaluation cannot know whether it would have matched.
  - A rule pairing explicit `ranges` with a `contextualBanditRef` buckets on
    the ranges (identical assignment to the JS SDK) but reports no bandit
    metadata, since no truthful propensity vector exists.
  - `RunExperiment` evaluates a copy of the caller's experiment and notifies
    subscribers with unused bandit attribution stripped.

## [v0.4.0](https://pkg.go.dev/github.com/growthbook/growthbook-golang@v0.4.0) - 2026-08-28

- **Breaking change:** `ExperimentCallback` gains a `*TrackingUserContext`
  parameter — the evaluating client's attributes and URL, the JS SDK
  `trackingCallback`'s user argument — before the extra-data parameter:
  `func(ctx, experiment, result, userCtx, extraData)`. Existing callbacks
  need the one added parameter to compile. The same user context is stamped
  on each buffered `TrackingData` as its `user` field, snapshotted at
  evaluation time. `EventUserContext` is now an alias of the new
  `TrackingUserContext` type; event logger code is unaffected.
- **Behavior change (JS parity):** `EvalFeature` now fires `ExperimentCallback`
  and plugin `OnExperimentViewed` for every experiment assignment made during
  evaluation, in evaluation order — including passthrough assignments (e.g.
  the control arm of a monitored ramp step) and assignments made while
  evaluating prerequisite features. Previously only the experiment that
  decided the served value was reported, so those exposures were silently
  dropped. Feature-usage callbacks fire before experiment callbacks. Unlike
  the JS SDK, callbacks are deduplicated per evaluation, not per client
  lifetime — repeat evaluations fire them again (the deferred tracking
  buffer dedupes for its lifetime, and analysis dedupes exposures at query
  time).
- **Behavior change (JS parity):** `FeatureUsageCallback` and plugin
  `OnFeatureEvaluated` now also fire for prerequisite features evaluated
  along the way, not just the requested feature. A feature is reported once
  per evaluation unless its value changed.
- **Behavior change (JS parity):** forced variations (`force`, forced
  variations set on the client, querystring overrides) no longer fire
  tracking callbacks — from `RunExperiment` or from a feature's experiment
  rules in `EvalFeature`. These are not randomized exposures and the JS SDK
  has never tracked them.
- Added deferred tracking, the Go equivalent of the JS SDK's deferred
  tracking queue, for servers that forward exposures to client SDKs (e.g.
  remote evaluation) instead of tracking via callbacks. Enable it with the
  `WithDeferredTracking` option — typically on a per-request child client,
  which acts as the user context — and every experiment exposure produced by
  the standard evaluation methods is buffered: read it with
  `Client.DeferredTrackingCalls` (which returns detached copies, safe to
  retain or mutate) and empty it with `Client.ClearDeferredTrackingCalls`.
  The buffer deduplicates by `TrackingData.DedupeKey` (the same fields as
  the JS SDK's dedupe key) over its lifetime and keeps first-seen order.
  `TrackingData` serializes to the
  JS SDK's `TrackingData` shape, compatible with `setDeferredTrackingCalls`.
  Callbacks and plugins are unaffected and keep firing per evaluation.
- **Behavior change:** `Namespace` and `BucketRange` now marshal to their
  payload tuple forms (`[id, start, end]` and `[min, max]`), matching what
  they unmarshal from and what other SDKs emit. Previously they marshaled as
  structs that could not be re-parsed, which broke JSON round-trips of
  experiments (including deferred-tracking deep copies) for any experiment
  carrying a namespace, ranges, or filters.

## [v0.3.0](https://pkg.go.dev/github.com/growthbook/growthbook-golang@v0.3.0) - 2026-08-26

- **Behavior change (JS parity):** attribute values that are falsy in JS
  (`0`, `false`, `""`, `null`) now count as missing when resolving hash
  attributes — affected users fall out of experiments and coverage rollouts
  (or fall through to the fallback attribute) instead of being bucketed.
  Applies to experiment assignment, rollout inclusion, and sticky bucket
  fallback lookups.
- **Behavior change (JS parity):** `urlPatterns`, `url`, `groups`, and
  `status` on feature rules are no longer applied during evaluation and are
  now deprecated — the JS SDK has never supported them on feature rules, and
  payloads served by the GrowthBook API never include them (support existed
  only in v0.2.9, for hand-built or custom feature payloads). Rules relying
  on `status: "draft"` as an off-switch will start serving. Experiment-level
  targeting via `RunExperiment` is unchanged.
- **Behavior change (JS parity):** `fallbackAttribute` (on rules and
  experiments) is only consulted when a sticky bucket service is configured
  and sticky bucketing isn't disabled, matching the JS SDK. Without a sticky
  bucket service, users missing the primary hash attribute are now excluded
  from those experiments instead of being bucketed by the fallback.
- Coverage rollouts on force rules now pass the rule's `fallbackAttribute`
  when sticky bucketing is active (previously never passed).
- Added `Client.LogEvent` for logging custom events — the Go equivalent of
  the JS SDK's `logEvent` — with the `WithEventLogger` option and an optional
  `EventLoggerPlugin` plugin interface. `GrowthBookTrackingPlugin` implements
  it, batching custom events to the ingestor alongside automatic events.
- Tracking events are marshaled individually at enqueue time, so one
  unserializable value drops only that event instead of a whole batch.
- `WithSseMaxRetryInterval(0)` or negative values keep the safe default
  backoff cap instead of reintroducing unbounded backoff, and
  `WithSseDataSource(nil)` is ignored safely.
- Fixed a data race on the sticky bucket assignments cache: it is shared by
  reference between a client and its clones and was mutated during evaluation
  without synchronization. The cache is now mutex-guarded, and assignment
  documents are no longer mutated in place once stored.
- Concurrent sticky bucket saves for the same user now merge instead of
  overwriting each other (saves are serialized per document key). The
  guarantee is scoped to a client and its clones: independently constructed
  clients or separate processes sharing one `StickyBucketService` can still
  race at the service, whose `SaveAssignments` is last-write-wins.
- Cache-miss reads of sticky bucket assignment docs run under the same
  per-document lock as saves, so a read racing a save can no longer
  re-install a stale doc after the save's fresher one was evicted from the
  bounded cache.
- The sticky bucket assignments cache is now bounded (LRU, 10000 entries by
  default) instead of growing with every attribute value evaluated. New
  `WithStickyBucketCacheSize` client option tunes or removes the bound.
- Direct (no-operator) boolean condition comparison now matches the JS SDK
  exactly: a condition like `{"userId": false}` no longer matches a missing or
  null attribute (JS: `value !== null && !!value === condition`). String and
  number conditions keep JS's coercive comparison (`value + ""`, `value * 1`).
  **Compatibility note:** no API changes, but boolean conditions evaluated
  against missing/null attributes now return false instead of matching `false`.
- Synced `cases.json` with the JS SDK conformance corpus (0.8.0 bodies; spec
  label 0.7.1 — the four contextual-bandit cases are skiplisted as CB rules are
  not implemented).
- Added a corpus-freshness CI check against the JS SDK cases corpus to catch
  missing or drifted cases (`tests/scripts/check_corpus_freshness.py`).

## [v0.2.1](https://pkg.go.dev/github.com/growthbook/growthbook-golang@v0.2.1) - 2025-01-25

- fix WithAttributeOverrides panic when applied to nil attributes

## [v0.2.0](https://pkg.go.dev/github.com/growthbook/growthbook-golang@v0.2.0) - 2025-01-25

- Major refactoring of the SDK to address concurrency issues, improving thread safety.
- Introduced feature options for client configuration.
- Separated shared and local data, enabling the creation of child client instances.
- Removed the custom GrowthBook context and adopted Go's native context for API calls.
- Switched to native JSON unmarshaling for better performance and compatibility.
- Extracted an internal value package for representing conditions and attribute values more robustly.
- Extracted an internal condition package with a more type-safe approach to condition representation.
- Updated spec.json to the latest 0.7.0 version and adopted a type-safe approach for parsing specs.
- Synchronized internal structures with the current state of the JavaScript SDK.
- Implemented background data sources for feature loading via polling and SSE streaming.

## [v0.1.4](https://pkg.go.dev/github.com/growthbook/growthbook-golang@v0.1.4) - 2023-08-05

- Fix numeric comparisons to use Javascript semantics.
- Provide access to last feature update time.
- Get to parity with JS SDK spec version v0.4.2.
- Implement and use new hash function.
- Add ranges, filters, URL targeting to feature rules.
- Add version comparison operators.
- Implement feature repository.
- Add encrypted features.
- CI improvements: Go version matrix tests.


## [v0.1.3](https://pkg.go.dev/github.com/growthbook/growthbook-golang@v0.1.3) - 2023-04-24

- Fix all JSON tests from v0.2.3 test spec.
- Add `UsedHash` and `FeatureID` fields in the `ExperimentResult` type.
- Improve logging for JSON tests.
- Handle hash value type variants.
- Update JSON cases to v0.2.3.


## [v0.1.2](https://pkg.go.dev/github.com/growthbook/growthbook-golang@v0.1.2) - 2023-04-24

- Allow arrays in attributes.
- Allow nil context in `GrowthBook` constructor.
    

## [v0.1.1](https://pkg.go.dev/github.com/growthbook/growthbook-golang@v0.1.1) - 2023-04-20

- Improve handling of array and slice values in attributes.
- Documentation improvements.
- CI setup.


## [v0.1.0](https://pkg.go.dev/github.com/growthbook/growthbook-golang@v0.1.0) - 2022-01-25

- Initial release.
