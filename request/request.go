package request

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/d-fi/GoFi/logger"
	"github.com/d-fi/GoFi/utils"
	"github.com/go-resty/resty/v2"
	"github.com/hashicorp/golang-lru/v2/expirable"
)

const (
	cacheSize = 1000
	cacheTTL  = 60 * time.Minute
)

var cache = expirable.NewLRU[string, []byte](cacheSize, nil, cacheTTL)
var publicAPIBaseURL = "https://api.deezer.com"

// publicQuotaCode is the public API's "Quota limit exceeded" error code.
const publicQuotaCode = 4

// signInCodes are the gateway error codes that mean the session is missing,
// expired or revoked.
var signInCodes = map[string]bool{
	"NEED_API_AUTH_REQUIRED":  true,
	"NEED_API_AUTH":           true,
	"NEED_USER_AUTH_REQUIRED": true,
}

// readyForGateway makes sure a session exists and that Deezer has not already
// demanded a sign-in. After such a demand no further gateway call is made.
func readyForGateway() error {
	if err := ensureSession(); err != nil {
		return err
	}
	return signInBlock()
}

// send performs one API call with a time limit. When the provider answers
// "too many requests" with a short deadline, send waits it out once and tries
// again. A longer deadline, or a second refusal, is returned as a
// RateLimitError that carries the provider's deadline.
func send(call func(ctx context.Context) (*resty.Response, error)) (*resty.Response, error) {
	for attempt := 1; ; attempt++ {
		ctx, cancel := APIContext(base())
		resp, err := call(ctx)
		cancel()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode() != http.StatusTooManyRequests {
			return resp, nil
		}
		var limited *RateLimitError
		errors.As(Refused(resp.StatusCode(), resp.Header()), &limited)
		pause := limited.RetryAfter.Sub(now())
		if attempt > 1 || limited.RetryAfter.IsZero() || pause > maxInlineWait {
			logger.Debug("Provider rate limit: %v", limited)
			return nil, limited
		}
		logger.Warn("Provider asked for a pause of %s; waiting once", pause.Round(time.Second))
		if err := wait(base(), max(pause, 0)); err != nil {
			return nil, err
		}
	}
}

func checkResponse(data []byte) (json.RawMessage, error) {
	logger.Debug("Checking API response")
	var apiResponse APIResponse
	if err := json.Unmarshal(data, &apiResponse); err != nil {
		logger.Debug("Failed to unmarshal API response: %v", err)
		return nil, fmt.Errorf("%w: %v", ErrBadAnswer, err)
	}

	switch errVal := apiResponse.Error.(type) {
	case string:
		if signInCodes[errVal] {
			return nil, requireSignIn(errVal)
		}
		logger.Debug("API error: %s", errVal)
		return nil, fmt.Errorf("API error: %s", errVal)
	case map[string]any:
		for code := range errVal {
			if signInCodes[code] {
				return nil, requireSignIn(code)
			}
		}
		var errorMessage strings.Builder
		for key, value := range errVal {
			fmt.Fprintf(&errorMessage, "%s: %v, ", key, value)
		}
		logger.Debug("API error: %v", errorMessage.String())
		return nil, fmt.Errorf("API error: %v", errorMessage.String())
	}

	logger.Debug("API response checked successfully")
	return apiResponse.Results, nil
}

// gatewayResults reads what the gateway said. A demand to sign in counts
// whatever the status is. After that an error status counts for more than
// the rest of the answer, which may be a page and no data at all.
func gatewayResults(resp *resty.Response) (json.RawMessage, error) {
	results, err := checkResponse(resp.Body())
	if errors.Is(err, ErrAuthRequired) {
		return nil, err
	}
	if refused := Refused(resp.StatusCode(), resp.Header()); refused != nil {
		return nil, refused
	}
	return results, err
}

func Request(body map[string]any, method string) ([]byte, error) {
	cacheKey := method + ":" + fmt.Sprintf("%v", body)
	if cachedData, ok := cache.Get(cacheKey); ok && len(cachedData) > 0 {
		logger.Debug("Cache hit for request with method: %s", method)
		return cachedData, nil
	}

	if err := readyForGateway(); err != nil {
		return nil, err
	}

	logger.Debug("Making request with method: %s", method)
	resp, err := send(func(ctx context.Context) (*resty.Response, error) {
		return Client.R().
			SetContext(ctx).
			SetBody(body).
			SetQueryParam("method", method).
			Post("/gateway.php")
	})

	if err != nil {
		logger.Debug("Failed to make request: %v", err)
		return nil, err
	}

	results, err := gatewayResults(resp)
	if err != nil {
		logger.Debug("Error in response: %v", err)
		return nil, err
	}

	cache.Add(cacheKey, results)
	logger.Debug("Request successful, response cached")
	return results, nil
}

func RequestGet(method string, params map[string]any, key ...string) ([]byte, error) {
	queryParams := utils.ConvertToQueryParams(params)
	cacheKeyPart := "get_request"
	if len(key) > 0 && key[0] != "" {
		cacheKeyPart = key[0]
	} else if encodedParams := encodeQueryParams(queryParams); encodedParams != "" {
		cacheKeyPart = encodedParams
	}
	cacheKey := method + ":" + cacheKeyPart
	if cachedData, ok := cache.Get(cacheKey); ok && len(cachedData) > 0 {
		logger.Debug("Cache hit for GET request with method: %s", method)
		return cachedData, nil
	}

	if err := readyForGateway(); err != nil {
		return nil, err
	}

	logger.Debug("Making GET request with method: %s", method)
	resp, err := send(func(ctx context.Context) (*resty.Response, error) {
		return Client.R().
			SetContext(ctx).
			SetQueryParams(queryParams).
			SetQueryParam("method", method).
			Get("/gateway.php")
	})

	if err != nil {
		logger.Debug("Failed to make GET request: %v", err)
		return nil, err
	}

	results, err := gatewayResults(resp)
	if err != nil {
		logger.Debug("Error in GET response: %v", err)
		return nil, err
	}

	cache.Add(cacheKey, results)
	logger.Debug("GET request successful, response cached")
	return results, nil
}

func encodeQueryParams(params map[string]string) string {
	values := url.Values{}
	for key, value := range params {
		values.Set(key, value)
	}
	return values.Encode()
}

func RequestPublicApi(slug string) ([]byte, error) {
	if cachedData, ok := cache.Get(slug); ok && len(cachedData) > 0 {
		logger.Debug("Cache hit for public API request: %s", slug)
		return cachedData, nil
	}

	// The public API answers without a session. Start one when an ARL is
	// configured, but do not let a session problem block a public call.
	if err := ensureSession(); err != nil {
		logger.Debug("Continuing without a Deezer session: %v", err)
	}

	logger.Debug("Making public API request: %s", slug)
	resp, err := send(func(ctx context.Context) (*resty.Response, error) {
		return Client.R().SetContext(ctx).Get(publicAPIBaseURL + slug)
	})
	if err != nil {
		logger.Debug("Failed to make public API request: %v", err)
		return nil, err
	}

	results := resp.Body()
	var errorResponse PublicAPIResponseError
	if err := json.Unmarshal(results, &errorResponse); err == nil {
		if errorResponse.Error.Code == publicQuotaCode {
			logger.Debug("Public API quota reached")
			return nil, &RateLimitError{}
		}
		if errorResponse.Error.Type != "" {
			logger.Debug("API error: %s - %s (Code: %d)", errorResponse.Error.Type, errorResponse.Error.Message, errorResponse.Error.Code)
			return nil, fmt.Errorf("API error: %s - %s (Code: %d)", errorResponse.Error.Type, errorResponse.Error.Message, errorResponse.Error.Code)
		}
	}
	if refused := Refused(resp.StatusCode(), resp.Header()); refused != nil {
		logger.Debug("Public API request failed: %s", resp.Status())
		return nil, fmt.Errorf("public API request failed: %w", refused)
	}

	cache.Add(slug, results)
	logger.Debug("Public API request successful, response cached")
	return results, nil
}
