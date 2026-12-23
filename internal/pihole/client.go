package pihole

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/lovelaze/nebula-sync/internal/pihole/model"
	"github.com/lovelaze/nebula-sync/version"
)

var userAgent = fmt.Sprintf("nebula-sync/%s", version.Version)

type Client interface {
	PostAuth(ctx context.Context) error
	DeleteSession(ctx context.Context) error
	GetTeleporter(ctx context.Context) ([]byte, error)
	PostTeleporter(ctx context.Context, payload []byte, teleporterRequest *model.PostTeleporterRequest) error
	GetConfig(ctx context.Context) (configResponse *model.ConfigResponse, err error)
	GetConfigDetails(ctx context.Context) (configDetails *model.ConfigDetails, err error)
	PatchConfig(ctx context.Context, patchRequest *model.PatchConfigRequest) error
	PostRunGravity(ctx context.Context) error
	String() string
	APIPath(target string) string
}

func NewClient(piHole model.PiHole, httpClient *http.Client) Client {
	logger := log.With().Str("client", piHole.Host()).Logger()
	return &client{
		piHole:     piHole,
		logger:     &logger,
		httpClient: httpClient,
	}
}

type client struct {
	piHole     model.PiHole
	auth       auth
	logger     *zerolog.Logger
	httpClient *http.Client
}

type auth struct {
	sid      string
	csrf     string
	validity int
	valid    bool
}

func (a *auth) verify() error {
	if !a.valid {
		return errors.New("invalid sid found")
	}

	return nil
}

func (client *client) PostAuth(ctx context.Context) error {
	client.logger.Debug().Msg("PostAuth")
	authResponse := model.AuthResponse{}

	reqBytes, err := json.Marshal(model.AuthRequest{Password: client.piHole.Password}) //nolint:gosec // mirror API model
	if err != nil {
		return client.wrapError(err, nil)
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		client.APIPath("/auth"),
		bytes.NewReader(reqBytes),
	)
	if err != nil {
		return client.wrapError(err, req)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)

	response, err := client.httpClient.Do(req)
	if err != nil {
		return client.wrapError(err, req)
	}
	defer response.Body.Close()

	if err := successfulHTTPStatus(response.StatusCode); err != nil {
		return client.wrapError(err, req)
	}

	body, err := io.ReadAll(response.Body)
	if err != nil {
		return client.wrapError(err, req)
	}

	if err = json.Unmarshal(body, &authResponse); err != nil {
		return client.wrapError(err, req)
	}

	client.auth = auth{
		sid:      authResponse.Session.Sid,
		csrf:     authResponse.Session.Csrf,
		validity: authResponse.Session.Validity,
		valid:    authResponse.Session.Valid,
	}

	return client.auth.verify()
}

func (client *client) DeleteSession(ctx context.Context) error {
	client.logger.Debug().Msg("Delete session")
	// Checked before verify: a client that never authenticated has nothing to log out, not a bad session.
	if client.auth.sid == "" {
		log.Debug().Msg("Trying to delete empty session")
		return nil
	}

	if err := client.auth.verify(); err != nil {
		return client.wrapError(err, nil)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, client.APIPath("auth"), nil)
	if err != nil {
		return client.wrapError(err, req)
	}

	req.Header.Set("Sid", client.auth.sid)
	req.Header.Set("User-Agent", userAgent)

	response, err := client.httpClient.Do(req)
	if err != nil {
		return client.wrapError(err, req)
	}
	defer response.Body.Close()

	if err := successfulHTTPStatus(response.StatusCode); err != nil {
		return client.wrapError(err, req)
	}

	return client.wrapError(err, req)
}

func (client *client) GetTeleporter(ctx context.Context) ([]byte, error) {
	client.logger.Debug().Msg("Get teleporter")
	if err := client.auth.verify(); err != nil {
		return nil, client.wrapError(err, nil)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, client.APIPath("teleporter"), nil)
	if err != nil {
		return nil, client.wrapError(err, req)
	}
	req.Header.Set("Sid", client.auth.sid)
	req.Header.Set("User-Agent", userAgent)

	response, err := client.httpClient.Do(req)
	if err != nil {
		return nil, client.wrapError(err, req)
	}
	defer response.Body.Close()

	if err := successfulHTTPStatus(response.StatusCode); err != nil {
		return nil, client.wrapError(err, req)
	}

	body, err := io.ReadAll(response.Body)
	return body, client.wrapError(err, req)
}

func (client *client) PostTeleporter(
	ctx context.Context,
	payload []byte,
	teleporterRequest *model.PostTeleporterRequest,
) error {
	client.logger.Debug().Any("payload", teleporterRequest).Msg("Post teleporter")

	if err := client.auth.verify(); err != nil {
		return client.wrapError(err, nil)
	}

	var requestBody bytes.Buffer
	writer := multipart.NewWriter(&requestBody)

	fileWriter, _ := writer.CreateFormFile("file", "config.zip")
	if _, err := io.Copy(fileWriter, bytes.NewReader(payload)); err != nil {
		return client.wrapError(err, nil)
	}

	if teleporterRequest != nil {
		jsonData, err := json.Marshal(teleporterRequest)
		if err != nil {
			return client.wrapError(err, nil)
		}
		if err = writer.WriteField("import", string(jsonData)); err != nil {
			return client.wrapError(err, nil)
		}
	}

	if err := writer.Close(); err != nil {
		return client.wrapError(err, nil)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.APIPath("teleporter"), &requestBody)
	if err != nil {
		return client.wrapError(err, req)
	}
	req.Header.Set("Sid", client.auth.sid)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("User-Agent", userAgent)

	response, err := client.httpClient.Do(req)
	if err != nil {
		return client.wrapError(err, req)
	}
	defer response.Body.Close()

	if err := successfulHTTPStatus(response.StatusCode); err != nil {
		return client.wrapError(err, req)
	}

	return nil
}

func (client *client) GetConfig(ctx context.Context) (*model.ConfigResponse, error) {
	var configResponse model.ConfigResponse
	client.logger.Debug().Msg("Get config")

	return &configResponse, client.fetchConfig(ctx, "", &configResponse)
}

// GetConfigDetails asks for the same configuration with every key wrapped in
// its value and its flags, which is the only way to learn that a key is pinned
// to an FTLCONF_ variable before writing to it and being told nothing.
func (client *client) GetConfigDetails(ctx context.Context) (*model.ConfigDetails, error) {
	var configDetails model.ConfigDetails
	client.logger.Debug().Msg("Get config details")

	return &configDetails, client.fetchConfig(ctx, "detailed=true", &configDetails)
}

func (client *client) fetchConfig(ctx context.Context, query string, out any) error {
	if err := client.auth.verify(); err != nil {
		return client.wrapError(err, nil)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, client.APIPath("config"), nil)
	if err != nil {
		return client.wrapError(err, req)
	}
	req.URL.RawQuery = query
	req.Header.Set("Sid", client.auth.sid)
	req.Header.Set("User-Agent", userAgent)

	response, err := client.httpClient.Do(req)
	if err != nil {
		return client.wrapError(err, req)
	}
	defer response.Body.Close()

	if err := successfulHTTPStatus(response.StatusCode); err != nil {
		return client.wrapError(err, req)
	}

	body, err := io.ReadAll(response.Body)
	if err != nil {
		return client.wrapError(err, req)
	}

	if err := json.Unmarshal(body, out); err != nil {
		return client.wrapError(err, req)
	}

	return nil
}

func (client *client) PatchConfig(ctx context.Context, patchRequest *model.PatchConfigRequest) error {
	client.logger.Debug().Any("payload", patchRequest).Msgf("Patch config")
	if err := client.auth.verify(); err != nil {
		return client.wrapError(err, nil)
	}

	reqBytes, err := json.Marshal(patchRequest)
	if err != nil {
		return client.wrapError(err, nil)
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPatch,
		client.APIPath("config"),
		bytes.NewReader(reqBytes),
	)
	if err != nil {
		return client.wrapError(err, req)
	}
	req.Header.Set("Sid", client.auth.sid)
	req.Header.Set("User-Agent", userAgent)

	response, err := client.httpClient.Do(req)
	if err != nil {
		return client.wrapError(err, req)
	}
	defer response.Body.Close()

	if err := successfulHTTPStatus(response.StatusCode); err != nil {
		return client.wrapError(err, req)
	}

	return client.wrapError(err, req)
}

func (client *client) PostRunGravity(ctx context.Context) error {
	client.logger.Debug().Msg("Post run gravity")
	if err := client.auth.verify(); err != nil {
		return client.wrapError(err, nil)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.APIPath("action/gravity"), nil)
	if err != nil {
		return client.wrapError(err, req)
	}
	req.Header.Set("Sid", client.auth.sid)
	req.Header.Set("User-Agent", userAgent)

	response, err := client.httpClient.Do(req)
	if err != nil {
		return client.wrapError(err, req)
	}
	defer response.Body.Close()

	if err := successfulHTTPStatus(response.StatusCode); err != nil {
		return client.wrapError(err, req)
	}

	return err
}

func (client *client) String() string {
	return client.piHole.Host()
}

func (client *client) APIPath(target string) string {
	if client.piHole.URL == nil {
		return ""
	}

	return client.piHole.URL.JoinPath("api", target).String()
}

func (client *client) wrapError(err error, req *http.Request) error {
	if err != nil {
		if req != nil {
			return fmt.Errorf("%s: %w", req.URL.String(), err)
		}
		return fmt.Errorf("%s: %w", client.String(), err)
	}
	return nil
}

func successfulHTTPStatus(statusCode int) error {
	if statusCode >= 200 && statusCode <= 299 {
		return nil
	}

	return fmt.Errorf("unexpected status code: %d", statusCode)
}
