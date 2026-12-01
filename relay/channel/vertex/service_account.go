package vertex

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/sync/singleflight"
)

type Credentials struct {
	ProjectID    string `json:"project_id"`
	PrivateKeyID string `json:"private_key_id"`
	PrivateKey   string `json:"private_key"`
	ClientEmail  string `json:"client_email"`
	ClientID     string `json:"client_id"`
}

// accessTokenRefreshMargin is how long before Google's expiry a cached token
// is replaced, so a request never starts with a token about to expire.
const accessTokenRefreshMargin = 5 * time.Minute

type cachedAccessToken struct {
	token     string
	identity  string
	expiresAt time.Time
}

var (
	// accessTokens holds one entry per channel key slot (channel id, plus the
	// key index on multi-key channels).
	accessTokens       sync.Map
	accessTokenFlights singleflight.Group
	// Token exchange functions are replaced in tests.
	fetchAccessToken      = requestAccessToken
	fetchOwnedAccessToken = requestOwnedVertexAccessToken
)

func getAccessToken(ctx context.Context, a *Adaptor, info *relaycommon.RelayInfo) (string, error) {
	cacheKey := fmt.Sprintf("%d", info.ChannelId)
	if info.ChannelIsMultiKey {
		cacheKey = fmt.Sprintf("%d-%d", info.ChannelId, info.ChannelMultiKeyIndex)
	}
	creds := a.AccountCredentials
	// A replaced service-account key must not reuse the old key's token.
	identity := creds.ClientEmail + "\x00" + creds.PrivateKeyID
	owned := info.ChannelSetting.OwnedBaseURL != nil
	if owned {
		digest := sha256.Sum256([]byte(creds.PrivateKey))
		identity += string(digest[:])
	}
	if token, ok := loadAccessToken(cacheKey, identity); ok {
		return token, nil
	}
	proxy := info.ChannelSetting.Proxy
	refresh := accessTokenFlights.DoChan(cacheKey+"\x00"+identity, func() (any, error) {
		// A flight that finished just before this one may have stored a token.
		if token, ok := loadAccessToken(cacheKey, identity); ok {
			return token, nil
		}
		var token string
		var lifetime time.Duration
		var err error
		if owned {
			// The exchange has its own timeout and serves every waiter, even
			// if the request that started it has already disconnected.
			token, lifetime, err = fetchOwnedAccessToken(context.WithoutCancel(ctx), creds, proxy, nil)
		} else {
			token, lifetime, err = fetchAccessToken(creds, proxy)
		}
		if err != nil {
			return "", err
		}
		if lifetime > accessTokenRefreshMargin {
			accessTokens.Store(cacheKey, cachedAccessToken{
				token:     token,
				identity:  identity,
				expiresAt: time.Now().Add(lifetime - accessTokenRefreshMargin),
			})
		}
		return token, nil
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case result := <-refresh:
		if result.Err != nil {
			return "", result.Err
		}
		return result.Val.(string), nil
	}
}

func loadAccessToken(cacheKey, identity string) (string, bool) {
	value, ok := accessTokens.Load(cacheKey)
	if !ok {
		return "", false
	}
	entry := value.(cachedAccessToken)
	if entry.identity != identity || !time.Now().Before(entry.expiresAt) {
		return "", false
	}
	return entry.token, true
}

func ValidateServiceAccountKey(creds Credentials) error {
	key, err := parseServiceAccountRSAKey(creds.PrivateKey)
	if err != nil {
		return err
	}
	if key.N.BitLen() < 2048 || key.N.BitLen() > 4096 {
		return fmt.Errorf("unsupported service account RSA key size")
	}
	return nil
}

func parseServiceAccountRSAKey(privateKeyPEM string) (*rsa.PrivateKey, error) {

	privateKeyPEM = strings.ReplaceAll(privateKeyPEM, "-----BEGIN PRIVATE KEY-----", "")
	privateKeyPEM = strings.ReplaceAll(privateKeyPEM, "-----END PRIVATE KEY-----", "")
	privateKeyPEM = strings.ReplaceAll(privateKeyPEM, "\r", "")
	privateKeyPEM = strings.ReplaceAll(privateKeyPEM, "\n", "")
	privateKeyPEM = strings.ReplaceAll(privateKeyPEM, "\\n", "")

	block, _ := pem.Decode([]byte("-----BEGIN PRIVATE KEY-----\n" + privateKeyPEM + "\n-----END PRIVATE KEY-----"))
	if block == nil {
		return nil, fmt.Errorf("failed to parse PEM block containing the private key")
	}

	privateKey, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}

	rsaPrivateKey, ok := privateKey.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("not an RSA private key")
	}

	return rsaPrivateKey, nil
}

func createSignedJWT(email, privateKeyPEM string) (string, error) {
	rsaPrivateKey, err := parseServiceAccountRSAKey(privateKeyPEM)
	if err != nil {
		return "", err
	}

	now := time.Now()
	claims := jwt.MapClaims{
		"iss":   email,
		"scope": "https://www.googleapis.com/auth/cloud-platform",
		"aud":   vertexOAuthTokenURL,
		"exp":   now.Add(time.Minute * 35).Unix(),
		"iat":   now.Unix(),
	}

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	signedToken, err := token.SignedString(rsaPrivateKey)
	if err != nil {
		return "", err
	}

	return signedToken, nil
}

func AcquireAccessToken(creds Credentials, proxy string) (string, error) {
	token, _, err := requestAccessToken(creds, proxy)
	return token, err
}

// requestAccessToken signs a JWT for the service account and exchanges it for
// an access token. It returns the token and how long Google says it lasts.
func requestAccessToken(creds Credentials, proxy string) (string, time.Duration, error) {
	signedJWT, err := createSignedJWT(creds.ClientEmail, creds.PrivateKey)
	if err != nil {
		return "", 0, fmt.Errorf("failed to create signed JWT: %w", err)
	}
	token, lifetime, err := exchangeJwtForAccessToken(signedJWT, proxy)
	if err != nil {
		return "", 0, fmt.Errorf("failed to exchange JWT for access token: %w", err)
	}
	return token, lifetime, nil
}

// exchangeJwtForAccessToken trades a signed service-account JWT for an access
// token at Google's OAuth endpoint. It goes through the channel proxy only and
// always verifies the certificate; the channel's TLS setting does not apply.
// Without an expires_in field the token is assumed to last one hour, Google's
// documented lifetime.
const vertexOAuthBaseURL = "https://www.googleapis.com"
const vertexOAuthTokenURL = vertexOAuthBaseURL + "/oauth2/v4/token"

func exchangeJwtForAccessToken(signedJWT string, proxy string) (string, time.Duration, error) {
	client, err := service.GetHttpClientWithProxy(proxy)
	if err != nil {
		return "", 0, err
	}
	return exchangeVertexJWT(context.Background(), client, signedJWT)
}

// Supplier OAuth always uses Google's fixed endpoint and the same protected
// dialer as inference. The optional transport is the controller's test hook.
func requestOwnedVertexAccessToken(ctx context.Context, creds Credentials, proxy string, transport http.RoundTripper) (string, time.Duration, error) {
	base := vertexOAuthBaseURL
	client, err := service.GetHttpClientWithProxySettings(proxy, dto.ChannelSettings{OwnedBaseURL: &base})
	if err != nil {
		return "", 0, err
	}
	if transport != nil {
		copy := *client
		copy.Transport = transport
		client = &copy
	}
	jwt, err := createSignedJWT(creds.ClientEmail, creds.PrivateKey)
	if err != nil {
		return "", 0, err
	}
	return exchangeVertexJWT(ctx, client, jwt)
}

func exchangeVertexJWT(ctx context.Context, client *http.Client, signedJWT string) (string, time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	data := url.Values{}
	data.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	data.Set("assertion", signedJWT)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, vertexOAuthTokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		// The signed assertion and upstream response are secret-bearing.
		return "", 0, fmt.Errorf("Vertex AI token exchange failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("Vertex AI token exchange failed (HTTP %d)", resp.StatusCode)
	}
	var result struct {
		Token   string `json:"access_token"`
		Expires int64  `json:"expires_in"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&result) != nil || result.Token == "" {
		return "", 0, fmt.Errorf("Vertex AI token exchange returned no valid token")
	}
	lifetime := time.Hour
	if result.Expires > 0 {
		lifetime = time.Duration(min(result.Expires, 86400)) * time.Second
	}
	return result.Token, lifetime, nil
}
