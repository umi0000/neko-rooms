package keycloak

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const cacheLifetime = 60 * time.Second

type User struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
}

type Client struct {
	httpClient   *http.Client
	clientID     string
	clientSecret string
	tokenURL     string
	usersURL     string

	mu         sync.Mutex
	cached     []User
	cachedErr  error
	cachedTill time.Time
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
}

type userRepresentation struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	FirstName   string `json:"firstName"`
	LastName    string `json:"lastName"`
}

// New builds a client from the issuer and confidential OIDC client settings.
// The issuer must identify a Keycloak realm (for example /realms/example).
func New(issuer, clientID, clientSecret string) (*Client, error) {
	return newClient(http.DefaultClient, issuer, clientID, clientSecret)
}

func newClient(httpClient *http.Client, issuer, clientID, clientSecret string) (*Client, error) {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if clientID == "" || clientSecret == "" {
		return nil, errors.New("Keycloak requires a client ID and client secret")
	}

	u, err := url.Parse(issuer)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return nil, errors.New("Keycloak issuer URL is invalid")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[len(parts)-2] != "realms" || !safeRealm(parts[len(parts)-1]) {
		return nil, errors.New("Keycloak issuer URL must include a realm path")
	}
	realm := parts[len(parts)-1]
	basePath := strings.Join(parts[:len(parts)-2], "/")
	if basePath != "" {
		basePath = "/" + basePath
	}
	pathPrefix := basePath + "/realms/" + realm

	token := *u
	token.Path = pathPrefix + "/protocol/openid-connect/token"
	token.RawPath = ""
	admin := *u
	admin.Path = basePath + "/admin/realms/" + realm + "/users"
	admin.RawPath = ""

	return &Client{
		httpClient:   httpClient,
		clientID:     clientID,
		clientSecret: clientSecret,
		tokenURL:     token.String(),
		usersURL:     admin.String() + "?max=1000&briefRepresentation=true",
	}, nil
}

func safeRealm(realm string) bool {
	if realm == "" || realm == "." || realm == ".." || strings.ContainsAny(realm, "/\\%") {
		return false
	}
	return true
}

// Users returns Keycloak users, caching both successful and failed lookups for
// one minute. A failed service-account request is intentionally not retried on
// every browser request.
func (c *Client) Users(ctx context.Context) ([]User, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if time.Now().Before(c.cachedTill) {
		return cloneUsers(c.cached), c.cachedErr
	}

	users, err := c.fetchUsers(ctx)
	c.cached = cloneUsers(users)
	c.cachedErr = err
	c.cachedTill = time.Now().Add(cacheLifetime)
	return cloneUsers(c.cached), c.cachedErr
}

func (c *Client) fetchUsers(ctx context.Context) ([]User, error) {
	form := url.Values{
		"grant_type": {"client_credentials"},
		"client_id":  {c.clientID},
	}
	tokenRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	tokenRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokenRequest.SetBasicAuth(c.clientID, c.clientSecret)
	tokenReply, err := c.httpClient.Do(tokenRequest)
	if err != nil {
		return nil, err
	}
	defer tokenReply.Body.Close()
	if tokenReply.StatusCode < http.StatusOK || tokenReply.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("Keycloak token request returned HTTP %d", tokenReply.StatusCode)
	}
	var token tokenResponse
	if err := json.NewDecoder(tokenReply.Body).Decode(&token); err != nil || token.AccessToken == "" {
		return nil, errors.New("Keycloak token response did not contain an access token")
	}

	usersRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, c.usersURL, nil)
	if err != nil {
		return nil, err
	}
	usersRequest.Header.Set("Authorization", "Bearer "+token.AccessToken)
	usersResponse, err := c.httpClient.Do(usersRequest)
	if err != nil {
		return nil, err
	}
	defer usersResponse.Body.Close()
	if usersResponse.StatusCode < http.StatusOK || usersResponse.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("Keycloak user request returned HTTP %d", usersResponse.StatusCode)
	}
	var representations []userRepresentation
	if err := json.NewDecoder(usersResponse.Body).Decode(&representations); err != nil {
		return nil, err
	}
	users := make([]User, 0, len(representations))
	for _, representation := range representations {
		name := strings.TrimSpace(strings.TrimSpace(representation.FirstName) + " " + strings.TrimSpace(representation.LastName))
		if name == "" {
			name = representation.DisplayName
		}
		if name == "" {
			name = representation.Username
		}
		users = append(users, User{Username: representation.Username, DisplayName: name})
	}
	return users, nil
}

func cloneUsers(users []User) []User {
	if users == nil {
		return nil
	}
	return append([]User(nil), users...)
}
