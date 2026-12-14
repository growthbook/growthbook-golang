package growthbook

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/growthbook/growthbook-golang/internal/condition"
)

type FeatureApiResponse struct {
	Status                     int                         `json:"status"`
	Features                   FeatureMap                  `json:"features"`
	DateUpdated                time.Time                   `json:"dateUpdated"`
	SavedGroups                condition.SavedGroups       `json:"savedGroups"`
	EncryptedFeatures          string                      `json:"encryptedFeatures"`
	EncryptedSavedGroups       string                      `json:"encryptedSavedGroups,omitempty"`
	ContextualBandits          ContextualBanditDefinitions `json:"contextualBandits"`
	EncryptedContextualBandits string                      `json:"encryptedContextualBandits"`
	Interleavings              InterleavingDefinitions     `json:"interleavings"`
	EncryptedInterleavings     string                      `json:"encryptedInterleavings,omitempty"`
	SseSupport                 bool
	Etag                       string
	// raw is the JSON the response was decoded from, kept for ReducePayload and
	// persisted verbatim to a FeatureCache (parsed conditions do not marshal
	// back to JSON without loss).
	raw json.RawMessage
}

// UnmarshalJSON decodes a response and keeps its JSON, so the client can
// reduce the payload with metadata and keys this SDK doesn't model.
func (r *FeatureApiResponse) UnmarshalJSON(data []byte) error {
	type plain FeatureApiResponse
	var resp plain
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	resp.Status, resp.SseSupport, resp.Etag = r.Status, r.SseSupport, r.Etag
	*r = FeatureApiResponse(resp)
	r.raw = append(json.RawMessage(nil), data...)
	return nil
}

const userAgent = "Growhthbook Go SDK client"

// defaultRequestTimeout bounds a features API request when WithRequestTimeout
// isn't set.
const defaultRequestTimeout = 10 * time.Second

func (c *Client) CallFeatureApi(ctx context.Context, etag string) (*FeatureApiResponse, error) {
	apiResp := FeatureApiResponse{}

	if timeout := c.data.requestTimeout; timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	apiUrl := c.data.getApiUrl()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiUrl, nil)
	if err != nil {
		return nil, err
	}

	setReqHeaders(req, etag)
	resp, err := c.data.httpClient.Do(req)
	if err != nil {
		return nil, err
	}

	apiResp.Status = resp.StatusCode
	apiResp.Etag = resp.Header.Get("etag")
	apiResp.SseSupport = resp.Header.Get("x-sse-support") == "enabled"

	if resp.StatusCode == 304 {
		return &apiResp, nil
	}

	if resp.StatusCode != 200 {
		return &apiResp, fmt.Errorf("Error loading features, code: %d", resp.StatusCode)
	}

	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return &apiResp, err
	}

	c.logger.InfoContext(ctx, "Loading features")
	err = json.Unmarshal(body, &apiResp)
	if err != nil {
		c.logger.ErrorContext(ctx, "Error parsing features response", "error", err)
		return &apiResp, err
	}
	apiResp.raw = body

	return &apiResp, err
}

func setReqHeaders(req *http.Request, etag string) {
	req.Header.Set("User-Agent", userAgent)
	if etag != "" {
		req.Header.Add("If-None-Match", etag)
	}
}
