package growthbook

import (
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"time"

	"github.com/growthbook/growthbook-golang/internal/condition"
	"github.com/growthbook/growthbook-golang/internal/value"
)

type ClientOption func(*Client) error

// WithEnabled sets enabled switch to globally disable all experiments. Default true.
func WithEnabled(enabled bool) ClientOption {
	return func(c *Client) error {
		c.enabled = enabled
		return nil
	}
}

// WithApiHost sets the  GrowthBook API Host.
func WithApiHost(apiHost string) ClientOption {
	return func(c *Client) error {
		c.data.apiHost = apiHost
		return nil
	}
}

// WithClientKey sets client key used to fetch features from the GrowthBook API.
func WithClientKey(clientKey string) ClientOption {
	return func(c *Client) error {
		c.data.clientKey = clientKey
		return nil
	}
}

// WithDecryptionKey sets the key used to decrypt encrypted payload sections,
// including features, saved groups, contextual bandits, and interleavings.
func WithDecryptionKey(decryptionKey string) ClientOption {
	return func(c *Client) error {
		c.data.decryptionKey = decryptionKey
		return nil
	}
}

// WithAttributes sets attributes that used to assign variations.
func WithAttributes(attributes Attributes) ClientOption {
	return func(c *Client) error {
		c.setAttributes(value.Obj(attributes))
		return nil
	}
}

// WithContextualBandits sets contextual bandit definitions, normally
// delivered in the SDK payload.
func WithContextualBandits(bandits ContextualBanditDefinitions) ClientOption {
	return func(c *Client) error {
		c.data.contextualBandits = bandits
		c.data.banditsFromCode = true
		return nil
	}
}

// WithSavedGroups sets saved groups used to target the same group of users across multiple features and experiments.
func WithSavedGroups(savedGroups condition.SavedGroups) ClientOption {
	return func(c *Client) error {
		parsed, err := savedGroups.Normalize()
		if err != nil {
			return err
		}
		c.data.setSavedGroups(parsed)
		c.data.savedGroupsFromCode = true
		return nil
	}
}

// WithUrl sets url of the current page.
func WithUrl(rawUrl string) ClientOption {
	return func(c *Client) error {
		url, err := url.Parse(rawUrl)
		if err != nil {
			return err
		}
		c.url = url
		return nil
	}
}

// WithFeatures sets features definitions (usually pulled from an API or cache).
func WithFeatures(features FeatureMap) ClientOption {
	return func(c *Client) error {
		return c.SetFeatures(features)
	}
}

// WithJsonFeatures sets features definitions from JSON string.
func WithJsonFeatures(featuresJson string) ClientOption {
	return func(c *Client) error {
		return c.SetJSONFeatures(featuresJson)
	}
}

// WithEncryptedJsonFeatures sets features definitions from encrypted JSON string.
func WithEncryptedJsonFeatures(featuresJson string) ClientOption {
	return func(c *Client) error {
		return c.SetEncryptedJSONFeatures(featuresJson)
	}
}

// WithForcedVariations force specific experiments to always assign a specific variation (used for QA)
func WithForcedVariations(forcedVariations ForcedVariationsMap) ClientOption {
	return func(c *Client) error {
		c.forcedVariations = forcedVariations
		return nil
	}
}

// WithForcedFeatures forces specific features to always evaluate to a given value,
// bypassing rules and experiments. The result uses the "override" source. Useful for QA.
func WithForcedFeatures(forcedFeatures ForcedFeaturesMap) ClientOption {
	return func(c *Client) error {
		c.forcedFeatures = forcedFeatures
		return nil
	}
}

// WithGroups sets legacy group membership for the user, used by experiments that
// declare a `groups` array. Distinct from saved groups, which power $inGroup
// conditions on `condition`.
func WithGroups(groups map[string]bool) ClientOption {
	return func(c *Client) error {
		c.groups = groups
		return nil
	}
}

// WithQaMode if true, random assignment is disabled and only explicitly forced variations are used.
func WithQaMode(qaMode bool) ClientOption {
	return func(c *Client) error {
		c.qaMode = qaMode
		return nil
	}
}

// WithHttpClient sets http client for GrowthBook API calls.
func WithHttpClient(httpClient *http.Client) ClientOption {
	return func(c *Client) error {
		c.data.httpClient = httpClient
		return nil
	}
}

// WithRequestTimeout bounds each features API request, from connecting to
// reading the whole response body. It applies to polling, manual refreshes and
// the initial SSE load, but not to the SSE stream itself. The default is 10s;
// 0 disables the timeout. A timed-out request fails like any other fetch error,
// so the client keeps the features it already has.
func WithRequestTimeout(timeout time.Duration) ClientOption {
	return func(c *Client) error {
		if timeout < 0 {
			return fmt.Errorf("request timeout must not be negative, got %s", timeout)
		}
		c.data.requestTimeout = timeout
		return nil
	}
}

// WithLogger sets logger for GrowthBook client.
func WithLogger(logger *slog.Logger) ClientOption {
	return func(c *Client) error {
		c.logger = logger
		return nil
	}
}

// WithExtraData sets extra data that will be to callback calls.
func WithExtraData(extraData any) ClientOption {
	return func(c *Client) error {
		c.extraData = extraData
		return nil
	}
}

// WithExperimentCallback sets experiment callback function.
func WithExperimentCallback(cb ExperimentCallback) ClientOption {
	return func(c *Client) error {
		c.experimentCallback = cb
		return nil
	}
}

// WithFeatureUsageCallback sets feature usage callback function.
func WithFeatureUsageCallback(cb FeatureUsageCallback) ClientOption {
	return func(c *Client) error {
		c.featureUsageCallback = cb
		return nil
	}
}

// WithEventLogger sets a callback invoked by [Client.LogEvent] for every
// custom event.
func WithEventLogger(cb EventLogger) ClientOption {
	return func(c *Client) error {
		c.eventLogger = cb
		return nil
	}
}

// WithInterleaveExposureCallback sets a callback invoked by [Interleave] for
// every interleaved impression.
func WithInterleaveExposureCallback(cb InterleaveExposureCallback) ClientOption {
	return func(c *Client) error {
		c.interleaveExposureCallback = cb
		return nil
	}
}

// StickyBucketAttributes is a map of attribute names to attribute values
type StickyBucketAttributes map[string]string

// WithStickyBucketService adds a sticky bucket service to the client
func WithStickyBucketService(service StickyBucketService) ClientOption {
	return func(c *Client) error {
		c.stickyBucketService = service
		return nil
	}
}

// WithStickyBucketCacheSize bounds the client's in-memory sticky bucket
// assignments cache to size entries with LRU eviction. The cache holds one
// entry per attribute value evaluated, so a long-lived multi-user client
// grows it with every new user; evicting an entry only costs a re-fetch
// from the StickyBucketService. size <= 0 removes the bound. The default
// is 10000 entries.
func WithStickyBucketCacheSize(size int) ClientOption {
	return func(c *Client) error {
		c.stickyBucketAssignments = newStickyBucketCache(size)
		return nil
	}
}

// WithStickyBucketAttributes sets sticky bucket attributes for the client
func WithStickyBucketAttributes(attributes StickyBucketAttributes) ClientOption {
	return func(c *Client) error {
		c.stickyBucketAttributes = attributes
		return nil
	}
}

// WithPlugins adds plugins to the client. Plugins are initialized
// after all client options are applied and are shared with child clients.
func WithPlugins(plugins ...Plugin) ClientOption {
	return func(c *Client) error {
		c.data.plugins = append(c.data.plugins, plugins...)
		return nil
	}
}

// WithGrowthBookTracking is a convenience option that adds a
// GrowthBookTrackingPlugin to the client with the given configuration.
func WithGrowthBookTracking(config TrackingPluginConfig) ClientOption {
	return func(c *Client) error {
		plugin := NewGrowthBookTrackingPlugin(config)
		c.data.plugins = append(c.data.plugins, plugin)
		return nil
	}
}

// WithTrackingBuffer attaches a caller-owned buffer that collects every
// experiment exposure produced by evaluation (passthrough and prerequisite
// assignments included) for forwarding to a client SDK — read it with
// TrackingBuffer.TrackingCalls or Client.DeferredTrackingCalls. Buffering is
// independent of callbacks and plugins, which still fire. Clients cloned
// from this one share the attached buffer — attach a fresh buffer per
// request or user scope. A nil buffer detaches.
func WithTrackingBuffer(b *TrackingBuffer) ClientOption {
	return func(c *Client) error {
		c.trackingBuffer = b
		return nil
	}
}

// WithDeferredTracking buffers every experiment exposure produced by
// evaluation for later retrieval with Client.DeferredTrackingCalls. It is
// the convenience form of WithTrackingBuffer(NewTrackingBuffer()) — use that
// form to hold the buffer handle yourself.
func WithDeferredTracking() ClientOption {
	return WithTrackingBuffer(NewTrackingBuffer())
}

// Child client instance options

// WithEnabled creates child client instance with updated enabled switch.
func (c *Client) WithEnabled(enabled bool) (*Client, error) {
	return c.cloneWith(WithEnabled(enabled))
}

// WithQaMode creates child client instance with updated qaMode switch.
func (c *Client) WithQaMode(qaMode bool) (*Client, error) {
	return c.cloneWith(WithQaMode(qaMode))
}

// WithLogger creates child client instance that uses provided logger.
func (c *Client) WithLogger(logger *slog.Logger) (*Client, error) {
	return c.cloneWith(WithLogger(logger))
}

// WithAttributes creates child client instance that uses provided attributes for evaluation.
func (c *Client) WithAttributes(attributes Attributes) (*Client, error) {
	return c.cloneWith(WithAttributes(attributes))
}

// WithAttributeOverrides creates child client instance with updated top-level attributes.
func (c *Client) WithAttributeOverrides(attributes Attributes) (*Client, error) {
	newAttrs := maps.Clone(c.attributes)
	maps.Copy(newAttrs, value.Obj(attributes))
	return c.cloneWith(withValueAttributes(newAttrs))
}

// WithUrl creates child client with updated current page URL.
func (c *Client) WithUrl(rawUrl string) (*Client, error) {
	return c.cloneWith(WithUrl(rawUrl))
}

// WithForcedVariations creates child client with updated forced variations.
func (c *Client) WithForcedVariations(forcedVariations ForcedVariationsMap) (*Client, error) {
	return c.cloneWith(WithForcedVariations(forcedVariations))
}

// WithForcedFeatures creates a child client whose forced feature values are
// merged over the parent's (child keys take precedence). The supplied map must
// not be mutated concurrently.
func (c *Client) WithForcedFeatures(forcedFeatures ForcedFeaturesMap) (*Client, error) {
	// Merge into the parent's forced features (child entries take precedence),
	// mirroring how the JS SDK combines global and user-scoped maps. The parent
	// is left untouched.
	merged := maps.Clone(c.forcedFeatures)
	if merged == nil {
		merged = make(ForcedFeaturesMap, len(forcedFeatures))
	}
	maps.Copy(merged, forcedFeatures)
	return c.cloneWith(WithForcedFeatures(merged))
}

// WithGroups creates child client with updated legacy group membership.
func (c *Client) WithGroups(groups map[string]bool) (*Client, error) {
	return c.cloneWith(WithGroups(groups))
}

// WithExtraData creates child client with extra data that will be sent to a callback.
func (c *Client) WithExtraData(extraData any) (*Client, error) {
	return c.cloneWith(WithExtraData(extraData))
}

// WithExperimentCallback creates child client with updated experiment callback function.
func (c *Client) WithExperimentCallback(cb ExperimentCallback) (*Client, error) {
	return c.cloneWith(WithExperimentCallback(cb))
}

// WithFeatureUsageCallback creates child client with udpated feature usage callback function.
func (c *Client) WithFeatureUsageCallback(cb FeatureUsageCallback) (*Client, error) {
	return c.cloneWith(WithFeatureUsageCallback(cb))
}

// WithEventLogger creates child client with updated event logger function.
func (c *Client) WithEventLogger(cb EventLogger) (*Client, error) {
	return c.cloneWith(WithEventLogger(cb))
}

// WithInterleaveExposureCallback creates child client with updated interleave exposure callback function.
func (c *Client) WithInterleaveExposureCallback(cb InterleaveExposureCallback) (*Client, error) {
	return c.cloneWith(WithInterleaveExposureCallback(cb))
}

// WithTrackingBuffer creates a child client that collects exposures into the
// given caller-owned buffer (nil detaches). Attach a fresh buffer per
// request or user scope; the child's own clones share it.
func (c *Client) WithTrackingBuffer(b *TrackingBuffer) (*Client, error) {
	return c.cloneWith(WithTrackingBuffer(b))
}

// WithDeferredTracking creates child client with deferred tracking enabled
// and a fresh internal buffer — the convenience form of
// WithTrackingBuffer(NewTrackingBuffer()).
func (c *Client) WithDeferredTracking() (*Client, error) {
	return c.cloneWith(WithDeferredTracking())
}

func withValueAttributes(value value.ObjValue) ClientOption {
	return func(c *Client) error {
		c.setAttributes(value)
		return nil
	}
}

func (c *Client) cloneWith(opts ...ClientOption) (*Client, error) {
	clone := c.clone()
	for _, opt := range opts {
		err := opt(clone)
		if err != nil {
			return nil, err
		}
	}
	return clone, nil
}

// WithFeaturesRefreshHandler sets a handler invoked after each feature refresh
// attempt by a background datasource or a manual RefreshFeatures call. Shared
// across child clients.
func WithFeaturesRefreshHandler(h FeaturesRefreshHandler) ClientOption {
	return func(c *Client) error {
		c.data.refreshHandler = h
		return nil
	}
}
