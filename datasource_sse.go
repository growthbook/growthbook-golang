package growthbook

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/tmaxmax/go-sse"
)

type SseDataSource struct {
	client           *Client
	cancel           context.CancelFunc
	ready            bool
	maxRetryInterval time.Duration
	logger           *slog.Logger
	mu               sync.RWMutex
}

// SseOption configures an SseDataSource.
type SseOption func(*SseDataSource)

// WithSseMaxRetryInterval sets the maximum backoff interval between reconnection
// attempts. Non-positive values keep the default cap.
func WithSseMaxRetryInterval(d time.Duration) SseOption {
	return func(ds *SseDataSource) {
		if d > 0 {
			ds.maxRetryInterval = d
		}
	}
}

const minbufsize = 64 * 1024
const maxbufsize = 10 * 1024 * 1024

// defaultMaxRetryInterval is the default cap for backoff delay between SSE reconnects.
const defaultMaxRetryInterval = 30 * time.Second

func WithSseDataSource(opts ...SseOption) ClientOption {
	return func(c *Client) error {
		ds := newSseDataSource(c)
		for _, opt := range opts {
			if opt != nil {
				opt(ds)
			}
		}
		c.data.dataSource = ds
		return nil
	}
}

func newSseDataSource(client *Client) *SseDataSource {
	return &SseDataSource{
		client:           client,
		maxRetryInterval: defaultMaxRetryInterval,
		logger:           client.logger.With("source", "Growthbook SSE datasource"),
	}
}

func (ds *SseDataSource) Start(ctx context.Context) error {
	ds.logger.InfoContext(ctx, "Starting")

	ctx, cancel := context.WithCancel(ctx)
	ds.cancel = cancel

	err := ds.loadData(ctx)
	if err != nil {
		return err
	}
	ds.logger.InfoContext(ctx, "First load finished")

	ds.mu.Lock()
	ds.ready = true
	ds.mu.Unlock()
	go ds.connect(ctx)
	ds.logger.InfoContext(ctx, "Started")

	return nil
}

func (ds *SseDataSource) Close() error {
	ds.mu.RLock()
	ready := ds.ready
	ds.mu.RUnlock()

	if !ready {
		return fmt.Errorf("datasource is not ready")
	}
	ds.logger.Info("Closing")
	ds.cancel()
	return nil
}

func (ds *SseDataSource) connect(ctx context.Context) error {
	sseUrl := ds.client.data.getSseUrl()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sseUrl, http.NoBody)
	if err != nil {
		return err
	}

	ds.setReqHeaders(req)
	sseClient := &sse.Client{
		HTTPClient: sseHttpClient(ds.client.data.httpClient),
		OnRetry:    ds.onRetry(ctx),
		Backoff: sse.Backoff{
			MaxInterval: ds.maxRetryInterval,
		},
	}
	sseConn := sseClient.NewConnection(req)
	buf := make([]byte, minbufsize)
	sseConn.Buffer(buf, maxbufsize)
	sseConn.SubscribeEvent("features", func(event sse.Event) {
		ds.processEvent(ctx, event)
	})
	err = sseConn.Connect()
	if err != nil && ctx.Err() == nil {
		ds.logger.ErrorContext(ctx, "SSE connection stopped", "error", err)
	}
	return err
}

// sseHttpClient returns a copy of client that reports a response other than a
// 200 event stream as a failed connection. go-sse retries failed connections
// with backoff, but stops for good when its response validator rejects one, so
// a single 502 from a proxy would end live updates.
func sseHttpClient(client *http.Client) *http.Client {
	c := *client
	c.Transport = &sseTransport{base: client.Transport}
	return &c
}

type sseTransport struct {
	base http.RoundTripper
}

func (t *sseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	res, err := base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	// Redirects are followed by http.Client, only the final response counts.
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return res, nil
	}
	if err := sse.DefaultValidator(res); err != nil {
		res.Body.Close()
		return nil, err
	}
	return res, nil
}

func (ds *SseDataSource) onRetry(ctx context.Context) func(err error, delay time.Duration) {
	return func(err error, delay time.Duration) {
		ds.logger.InfoContext(ctx, "Reconnect", "reason", err, "delay", delay)
		if err := ds.loadData(ctx); err != nil {
			ds.logger.ErrorContext(ctx, "Error loading features", "error", err)
		}
	}
}

func (ds *SseDataSource) processEvent(ctx context.Context, event sse.Event) {
	if event.Data == "" {
		return
	}
	ds.logger.Info("Updating features")
	applied, dateUpdated, err := ds.client.applyApiResponseJSON(event.Data)
	if err != nil {
		ds.logger.Error("Error updating features", "error", err)
	}
	ds.client.notifyRefreshOutcome(ctx, RefreshSourceSSE, applied, dateUpdated, err)
}

func (ds *SseDataSource) loadData(ctx context.Context) error {
	resp, err := ds.client.CallFeatureApi(ctx, "")
	if err != nil {
		ds.client.notifyRefresh(
			ctx,
			RefreshResult{
				Source: RefreshSourceSSE,
				Error:  err,
			})
		return err
	}

	if !resp.SseSupport {
		err := fmt.Errorf("sse is not supported")
		ds.client.notifyRefresh(
			ctx,
			RefreshResult{
				Source: RefreshSourceSSE,
				Error:  err,
			})
		return err
	}

	// A 200 payload always applies: applyApiResponse preserves omitted
	// sections, so partial responses update just what they carry (a
	// features-only guard here used to drop bandit- or saved-groups-only
	// updates entirely). This path never sends an ETag, so there is no 304
	// to skip.
	applied, dateUpdated, err := ds.client.applyApiResponse(resp)
	ds.client.notifyRefreshOutcome(ctx, RefreshSourceSSE, applied, dateUpdated, err)
	return err
}

func (ds *SseDataSource) setReqHeaders(req *http.Request) {
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Connection", "keep-alive")
	req.Header.Set("Cache", "no-cache")
}
