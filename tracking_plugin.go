package growthbook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"sync"
	"time"

	"github.com/growthbook/growthbook-golang/internal/value"
)

const (
	defaultIngestorHost = "https://us-east-1.gb-ingest.com"
	defaultBatchSize    = 100
	defaultBatchTimeout = 10 * time.Second
)

var (
	sdkVersionOnce  sync.Once
	sdkVersionValue string
)

// sdkVersion returns the module version of the growthbook-golang SDK,
// derived from go.mod via runtime/debug.ReadBuildInfo. The result is
// cached after the first call.
func sdkVersion() string {
	sdkVersionOnce.Do(func() {
		info, ok := debug.ReadBuildInfo()
		if !ok {
			sdkVersionValue = "unknown"
			return
		}
		// When used as a dependency, the main module version is the
		// consumer's version. Walk the dependency list instead.
		for _, dep := range info.Deps {
			if dep.Path == "github.com/growthbook/growthbook-golang" {
				sdkVersionValue = dep.Version
				return
			}
		}
		// If this IS the main module (running tests, etc.), use the
		// main module version.
		if info.Main.Path == "github.com/growthbook/growthbook-golang" {
			sdkVersionValue = info.Main.Version
			if sdkVersionValue == "(devel)" || sdkVersionValue == "" {
				sdkVersionValue = "dev"
			}
			return
		}
		sdkVersionValue = "unknown"
	})
	return sdkVersionValue
}

// TrackingPluginConfig configures the GrowthBookTrackingPlugin.
type TrackingPluginConfig struct {
	// IngestorHost is the GrowthBook event ingestor endpoint.
	// Defaults to "https://us-east-1.gb-ingest.com".
	IngestorHost string

	// BatchSize is the maximum number of events to accumulate before
	// flushing. Defaults to 100.
	BatchSize int

	// BatchTimeout is the maximum time to wait before flushing
	// accumulated events. Defaults to 10 seconds.
	BatchTimeout time.Duration

	// HTTPClient is used for sending events. If nil, the client's
	// HTTP client is used (which defaults to http.DefaultClient).
	HTTPClient *http.Client

	// Logger is used for error logging. If nil, the client's logger
	// is used.
	Logger *slog.Logger

	// DisableFeatureUsageEvents drops the built-in [EventFeatureEvaluated]
	// events, which are by far the noisiest stream. Experiment views and
	// custom events are unaffected. It is the Go equivalent of the JS
	// plugin's enableFeatureUsageEvents: false, inverted so the zero value
	// keeps the default (enabled). Like the JS plugin, it matches on the
	// event name, so a custom event logged via [Client.LogEvent] under the
	// name [EventFeatureEvaluated] is dropped as well.
	DisableFeatureUsageEvents bool

	// EventFilter, if set, is called for every event before it is
	// queued; returning false drops the event. It is the Go equivalent
	// of the JS plugin's eventFilter. The filter runs synchronously on
	// the evaluating goroutine, so it must be fast, safe for concurrent
	// use and must not modify the maps in [TrackingEventData]. A panic
	// in the filter is recovered and logged, and the event is dropped.
	EventFilter func(TrackingEventData) bool
}

// TrackingEventData is the event passed to [TrackingPluginConfig.EventFilter].
// It mirrors TrackingEventData in the JS tracking plugin.
type TrackingEventData struct {
	// EventName is the event name, e.g. [EventExperimentViewed],
	// [EventFeatureEvaluated] or a custom name passed to [Client.LogEvent].
	EventName string
	// Properties are the event properties. Never nil.
	Properties EventProperties
	// Attributes are the evaluating client's attributes.
	Attributes Attributes
	// URL is the evaluating client's URL, or "" if none is set.
	URL string
}

// trackingEvent is the JSON payload for a single tracking event, in the
// ingestor's EventPayload shape (same as the JS/Python tracking plugins).
type trackingEvent map[string]any

// GrowthBookTrackingPlugin sends experiment and feature evaluation
// events to the GrowthBook ingestor for warehouse analytics.
type GrowthBookTrackingPlugin struct {
	config     TrackingPluginConfig
	clientKey  string
	httpClient *http.Client
	logger     *slog.Logger

	initialized bool

	mu     sync.Mutex
	events []json.RawMessage
	timer  *time.Timer
	closed bool
	wg     sync.WaitGroup // tracks in-flight background sends
}

// NewGrowthBookTrackingPlugin creates a new tracking plugin with the
// given configuration. The plugin must be passed to WithPlugins or
// WithGrowthBookTracking when creating a client.
func NewGrowthBookTrackingPlugin(config TrackingPluginConfig) *GrowthBookTrackingPlugin {
	if config.IngestorHost == "" {
		config.IngestorHost = defaultIngestorHost
	}
	if config.BatchSize <= 0 {
		config.BatchSize = defaultBatchSize
	}
	if config.BatchTimeout <= 0 {
		config.BatchTimeout = defaultBatchTimeout
	}
	return &GrowthBookTrackingPlugin{
		config: config,
	}
}

// Init initializes the plugin with the client's configuration.
// If initialization fails the plugin remains uninitialised and all
// tracking calls become no-ops — SDK evaluation is never affected.
func (p *GrowthBookTrackingPlugin) Init(client *Client) error {
	p.clientKey = client.ClientKey()
	if p.clientKey == "" {
		return fmt.Errorf("growthbook tracking plugin requires a client key")
	}

	if p.config.HTTPClient != nil {
		p.httpClient = p.config.HTTPClient
	} else {
		p.httpClient = client.HttpClient()
	}

	if p.config.Logger != nil {
		p.logger = p.config.Logger
	} else {
		p.logger = client.Logger()
	}

	p.initialized = true
	return nil
}

// OnExperimentViewed is a no-op: built-in "Experiment Viewed" events
// arrive via OnEvent through the client's event-logger dispatch, which
// carries the user context the ingestor payload needs. Retained to
// satisfy the Plugin interface.
func (p *GrowthBookTrackingPlugin) OnExperimentViewed(ctx context.Context, experiment *Experiment, result *ExperimentResult) {
}

// OnFeatureEvaluated is a no-op: built-in "Feature Evaluated" events
// arrive via OnEvent through the client's event-logger dispatch.
// Retained to satisfy the Plugin interface.
func (p *GrowthBookTrackingPlugin) OnFeatureEvaluated(ctx context.Context, featureKey string, result *FeatureResult) {
}

// OnEvent enqueues an event from the client's event-logger dispatch: the
// built-in Experiment Viewed / Feature Evaluated events and custom events
// logged via [Client.LogEvent]. The payload mirrors the EventPayload shape
// used by the JS and Python tracking plugins (sdk-js
// plugins/growthbook-tracking.ts getEventPayload).
// No-op if the plugin was not successfully initialized. Skips feature usage
// events when [TrackingPluginConfig.DisableFeatureUsageEvents] is set, then
// events rejected by [TrackingPluginConfig.EventFilter].
func (p *GrowthBookTrackingPlugin) OnEvent(ctx context.Context, eventName string, properties EventProperties, userCtx *EventUserContext) {
	if !p.initialized {
		return
	}
	if p.config.DisableFeatureUsageEvents && eventName == EventFeatureEvaluated {
		return
	}
	if properties == nil {
		properties = EventProperties{}
	}
	if !p.keepEvent(ctx, TrackingEventData{
		EventName:  eventName,
		Properties: properties,
		Attributes: userCtx.Attributes,
		URL:        userCtx.URL,
	}) {
		return
	}
	event := trackingEvent{
		"event_name":      eventName,
		"properties_json": properties,
		"sdk_language":    "go",
		"sdk_version":     sdkVersion(),
		"url":             userCtx.URL,
	}
	addEventAttributes(event, userCtx.Attributes)
	p.enqueue(event)
}

// keepEvent reports whether the configured EventFilter accepts data; with
// no filter every event is kept. A panicking filter is recovered and the
// event dropped, as an exception in the JS plugin's filter drops it too.
func (p *GrowthBookTrackingPlugin) keepEvent(ctx context.Context, data TrackingEventData) (keep bool) {
	if p.config.EventFilter == nil {
		return true
	}
	defer func() {
		if r := recover(); r != nil {
			p.logger.ErrorContext(ctx, "Tracking EventFilter panicked, dropping event",
				"event", data.EventName, "error", r)
			keep = false
		}
	}()
	return p.config.EventFilter(data)
}

// Attribute keys lifted to top-level EventPayload fields; everything else
// goes into context_json. Mirrors parseAttributes in the JS tracking plugin.
var (
	eventIDAttrKeys = map[string]string{
		"user_id":    "user_id",
		"page_id":    "page_id",
		"session_id": "session_id",
	}
	eventOptionalAttrKeys = map[string]string{
		"utmCampaign": "utm_campaign",
		"utmContent":  "utm_content",
		"utmMedium":   "utm_medium",
		"utmSource":   "utm_source",
		"utmTerm":     "utm_term",
		"pageTitle":   "page_title",
	}
	eventDeviceIDAttrKeys = []string{"device_id", "anonymous_id", "id"}
)

// addEventAttributes splits attributes into the top-level EventPayload
// fields and the context_json object, like the JS plugin's parseAttributes:
// id fields are always present (scalars stringified, null otherwise — see
// identifierString), device_id falls back to anonymous_id then id, and
// UTM/page_title fields are only set when they hold a string.
func addEventAttributes(event trackingEvent, attributes Attributes) {
	nested := make(map[string]any, len(attributes))
	for k, v := range attributes {
		if _, ok := eventIDAttrKeys[k]; ok {
			continue
		}
		if _, ok := eventOptionalAttrKeys[k]; ok {
			continue
		}
		if k == "device_id" || k == "anonymous_id" || k == "id" {
			continue
		}
		nested[k] = v
	}
	event["context_json"] = nested

	for attrKey, field := range eventIDAttrKeys {
		event[field] = identifierString(attributes[attrKey])
	}
	event["device_id"] = nil
	for _, k := range eventDeviceIDAttrKeys {
		if truthy(attributes[k]) {
			event["device_id"] = identifierString(attributes[k])
			break
		}
	}
	for attrKey, field := range eventOptionalAttrKeys {
		if s, ok := attributes[attrKey].(string); ok && s != "" {
			event[field] = s
		}
	}
}

// identifierString returns an identifier attribute's value for the event
// payload: strings pass through, numeric and boolean scalars are stringified
// with the SDK's JS-toString semantics, everything else is nil. The JS
// plugin's parseString nulls all non-strings, but Go attributes commonly
// carry numeric ids (the README's examples do) and the SDK already
// stringifies them for hashing — nulling them here would strip attribution
// from every event. A deliberate, documented divergence from the JS plugin.
func identifierString(v any) any {
	val := value.New(v)
	switch val.Type() {
	case value.StrType, value.NumType, value.BoolType:
		return val.String()
	default:
		return nil
	}
}

// Close flushes any remaining events and releases resources. Safe to
// call multiple times.
func (p *GrowthBookTrackingPlugin) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	events := p.events
	p.events = nil
	p.mu.Unlock()

	// Wait for any in-flight background sends to complete.
	p.wg.Wait()

	if len(events) > 0 {
		// Synchronous flush on close with a reasonable timeout.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		p.sendBatch(ctx, events)
	}
	return nil
}

// enqueue adds an event to the batch. If the batch is full, it
// triggers an immediate background flush. If this is the first event
// in a new batch, it starts the timeout timer.
// Events are marshaled here, one by one, so a single unmarshalable
// value (e.g. NaN in LogEvent properties) drops only that event
// instead of failing the whole batch at send time.
func (p *GrowthBookTrackingPlugin) enqueue(event trackingEvent) {
	data, err := json.Marshal(event)
	if err != nil {
		p.logger.Error("Failed to marshal tracking event, dropping it", "error", err)
		return
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}

	p.events = append(p.events, data)

	if len(p.events) >= p.config.BatchSize {
		// Batch full — flush immediately.
		events := p.events
		p.events = nil
		if p.timer != nil {
			p.timer.Stop()
			p.timer = nil
		}
		// wg.Add must happen before unlock so Close's wg.Wait cannot
		// return while a send goroutine is about to be launched.
		p.wg.Add(1)
		p.mu.Unlock()
		go func() {
			defer p.wg.Done()
			p.sendBatch(context.Background(), events)
		}()
		return
	}

	// Start timer if this is the first event in a new batch.
	if p.timer == nil {
		p.timer = time.AfterFunc(p.config.BatchTimeout, p.timerFlush)
	}
	p.mu.Unlock()
}

// timerFlush is called by the batch timeout timer.
func (p *GrowthBookTrackingPlugin) timerFlush() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	events := p.events
	p.events = nil
	p.timer = nil
	// wg.Add must happen before unlock — same reasoning as enqueue.
	if len(events) > 0 {
		p.wg.Add(1)
	}
	p.mu.Unlock()

	if len(events) > 0 {
		go func() {
			defer p.wg.Done()
			p.sendBatch(context.Background(), events)
		}()
	}
}

// sendBatch POSTs a batch of events to the ingestor: a bare JSON array to
// {host}/track?client_key={key}, the contract the JS and Python SDKs use
// and the only one the ingestor documents. Content-Type text/plain matches
// those SDKs' requests. Delivery is best-effort: transient errors are
// logged and the batch is dropped. No retry is attempted to keep the
// implementation simple and avoid unbounded memory growth or complex
// retry state.
func (p *GrowthBookTrackingPlugin) sendBatch(ctx context.Context, events []json.RawMessage) {
	body, err := json.Marshal(events)
	if err != nil {
		p.logger.Error("Failed to marshal tracking events", "error", err)
		return
	}

	endpoint := p.config.IngestorHost + "/track?client_key=" + url.QueryEscape(p.clientKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		p.logger.Error("Failed to create tracking request", "error", err)
		return
	}
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("growthbook-go-sdk/%s", sdkVersion()))

	resp, err := p.httpClient.Do(req)
	if err != nil {
		p.logger.Error("Failed to send tracking events", "error", err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		p.logger.Error("Tracking ingestor returned non-success status", "status", resp.StatusCode)
	}
}
