package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/lovelaze/nebula-sync/version"
)

// maxResponseBytes caps what a peer can make this instance read.
const maxResponseBytes = 1 << 20

var (
	// ErrPeerURL is an address that cannot be dialled as written.
	ErrPeerURL = errors.New("peer url must be http or https and carry a host")
	// ErrPeerResponse is an answer that was not the json this protocol expects.
	ErrPeerResponse = errors.New("peer did not answer with a nebula-sync response")
)

var userAgent = fmt.Sprintf("nebula-sync/%s", version.Version)

// Client calls other nebula-sync instances, with the credential belonging to each peer.
type Client struct {
	http *http.Client
}

func NewClient(httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}

	return &Client{http: httpClient}
}

// Pair completes the exchange against a peer that minted a join code, spending the code.
func (c *Client) Pair(ctx context.Context, baseURL string, request PairRequest) (*PairResponse, error) {
	var response PairResponse
	if err := c.call(ctx, http.MethodPost, baseURL, PairPath, "", request, &response); err != nil {
		return nil, err
	}

	return &response, nil
}

// Identity asks a peer who it is, and is the check that pairing produced a working pair.
func (c *Client) Identity(ctx context.Context, baseURL, token string) (*Identity, error) {
	var identity Identity
	if err := c.call(ctx, http.MethodGet, baseURL, IdentityPath, token, nil, &identity); err != nil {
		return nil, err
	}

	return &identity, nil
}

// Records fetches what a peer publishes, as a plain read: nothing is conditional on the generation.
func (c *Client) Records(ctx context.Context, baseURL, token string) (*Records, error) {
	var records Records
	if err := c.call(ctx, http.MethodGet, baseURL, RecordsPath, token, nil, &records); err != nil {
		return nil, err
	}

	return &records, nil
}

// Status asks a peer how it is doing, which a pull reads after the records and never instead of them.
func (c *Client) Status(ctx context.Context, baseURL, token string) (*Status, error) {
	var status Status
	if err := c.call(ctx, http.MethodGet, baseURL, StatusPath, token, nil, &status); err != nil {
		return nil, err
	}

	return &status, nil
}

func (c *Client) call(
	ctx context.Context,
	method, baseURL, path, token string,
	payload, target any,
) error {
	endpoint, err := resolve(baseURL, path)
	if err != nil {
		return err
	}

	body, err := encode(payload)
	if err != nil {
		return err
	}

	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return fmt.Errorf("build peer request: %w", err)
	}

	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", userAgent)

	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	if token != "" {
		request.Header.Set("Authorization", AuthScheme+" "+token)
	}

	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("call peer: %w", err)
	}

	defer func() {
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}()

	return decode(response, target)
}

func decode(response *http.Response, target any) error {
	reader := io.LimitReader(response.Body, maxResponseBytes)

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return &Error{Status: response.StatusCode, Message: peerMessage(reader)}
	}

	if err := json.NewDecoder(reader).Decode(target); err != nil {
		return fmt.Errorf("%w: %w", ErrPeerResponse, err)
	}

	return nil
}

// peerMessage pulls the error field out of a peer's refusal, falling back to nothing.
func peerMessage(reader io.Reader) string {
	var body struct {
		Error string `json:"error"`
	}

	if err := json.NewDecoder(reader).Decode(&body); err != nil {
		return ""
	}

	return body.Error
}

// encode returns http.NoBody rather than nil for a request with no payload.
func encode(payload any) (io.Reader, error) {
	if payload == nil {
		return http.NoBody, nil
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode peer request: %w", err)
	}

	return bytes.NewReader(encoded), nil
}

// resolve joins a peer's base url with a protocol path, refusing anything but absolute http.
func resolve(baseURL, path string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", fmt.Errorf("%w, not %q", ErrPeerURL, baseURL)
	}

	return strings.TrimSuffix(parsed.String(), "/") + path, nil
}
