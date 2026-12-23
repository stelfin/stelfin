package signer

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Google Cloud KMS, over its REST API. An Ed25519 key there is EC_SIGN_ED25519.

const (
	kmsDefaultURL = "https://cloudkms.googleapis.com"
	kmsScope      = "https://www.googleapis.com/auth/cloudkms"
	// kmsMaxResponse bounds a response read.
	kmsMaxResponse = 1 << 20
)

var kmsKeyName = regexp.MustCompile(
	`^projects/[^/]+/locations/[^/]+/keyRings/[^/]+/cryptoKeys/[^/]+/cryptoKeyVersions/\d+$`)

// GCPKMSConfig names a key version and how to reach it.
type GCPKMSConfig struct {
	// KeyVersion is the full resource name of one key version.
	KeyVersion string
	// APIURL overrides the API root, for tests.
	APIURL string
	// CredentialsFile is a service account key file. Empty asks the metadata
	// server, which is how a workload on Google Cloud has an identity without
	// holding a secret.
	CredentialsFile string
	// MetadataHost overrides the metadata server, as GCE_METADATA_HOST does for
	// Google's own libraries.
	MetadataHost string
	HTTPClient   *http.Client
}

// GCPKMS is a KeyService backed by Google Cloud KMS.
type GCPKMS struct {
	cfg  GCPKMSConfig
	http *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
}

// NewGCPKMS returns a KeyService for one key version.
func NewGCPKMS(cfg GCPKMSConfig) (*GCPKMS, error) {
	if !kmsKeyName.MatchString(cfg.KeyVersion) {
		return nil, errors.New("signer: a KMS key is named projects/…/locations/…/keyRings/…/" +
			"cryptoKeys/…/cryptoKeyVersions/N")
	}
	if cfg.APIURL == "" {
		cfg.APIURL = kmsDefaultURL
	}
	cfg.APIURL = strings.TrimSuffix(cfg.APIURL, "/")
	if cfg.MetadataHost == "" {
		cfg.MetadataHost = "metadata.google.internal"
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: signTimeout}
	}
	return &GCPKMS{cfg: cfg, http: client}, nil
}

// PublicKey reads the key version's public key.
func (k *GCPKMS) PublicKey(ctx context.Context) (ed25519.PublicKey, error) {
	var out struct {
		PEM string `json:"pem"`
	}
	if err := k.call(ctx, http.MethodGet, "/publicKey", nil, &out); err != nil {
		return nil, err
	}
	block, _ := pem.Decode([]byte(out.PEM))
	if block == nil {
		return nil, errors.New("signer: KMS returned no PEM public key")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("signer: parse KMS public key: %w", err)
	}
	public, ok := parsed.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("signer: the KMS key is not EC_SIGN_ED25519")
	}
	return public, nil
}

// Sign signs message with the key version.
func (k *GCPKMS) Sign(ctx context.Context, message []byte) ([]byte, error) {
	var out struct {
		Signature []byte `json:"signature"`
	}
	in := map[string][]byte{"data": message}
	if err := k.call(ctx, http.MethodPost, ":asymmetricSign", in, &out); err != nil {
		return nil, err
	}
	return out.Signature, nil
}

func (k *GCPKMS) call(ctx context.Context, method, suffix string, in, out any) error {
	token, err := k.accessToken(ctx)
	if err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		encoded, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("signer: encode KMS request: %w", err)
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, k.cfg.APIURL+"/v1/"+k.cfg.KeyVersion+suffix, body)
	if err != nil {
		return fmt.Errorf("signer: build KMS request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return k.do(req, "KMS", out)
}

func (k *GCPKMS) do(req *http.Request, what string, out any) error {
	resp, err := k.http.Do(req)
	if err != nil {
		return fmt.Errorf("signer: %s unreachable: %w", what, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, kmsMaxResponse))
	if err != nil {
		return fmt.Errorf("signer: read %s response: %w", what, err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("signer: %s answered http %d", what, resp.StatusCode)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("signer: decode %s response: %w", what, err)
	}
	return nil
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

// accessToken returns a cached token, fetching another a minute before the
// last one runs out.
func (k *GCPKMS) accessToken(ctx context.Context) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.token != "" && time.Until(k.expires) > time.Minute {
		return k.token, nil
	}
	req, err := k.tokenRequest(ctx)
	if err != nil {
		return "", err
	}
	var got tokenResponse
	if err := k.do(req, "the Google token endpoint", &got); err != nil {
		return "", err
	}
	if got.AccessToken == "" {
		return "", errors.New("signer: the Google token endpoint returned no token")
	}
	k.token, k.expires = got.AccessToken, time.Now().Add(time.Duration(got.ExpiresIn)*time.Second)
	return k.token, nil
}

func (k *GCPKMS) tokenRequest(ctx context.Context) (*http.Request, error) {
	if k.cfg.CredentialsFile == "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+k.cfg.MetadataHost+
			"/computeMetadata/v1/instance/service-accounts/default/token", nil)
		if err != nil {
			return nil, fmt.Errorf("signer: build metadata request: %w", err)
		}
		req.Header.Set("Metadata-Flavor", "Google")
		return req, nil
	}

	// A service account signs a short-lived claim and trades it for a token.
	raw, err := os.ReadFile(k.cfg.CredentialsFile)
	if err != nil {
		return nil, fmt.Errorf("signer: read the service account file: %w", err)
	}
	var account struct {
		Email    string `json:"client_email"`
		Key      string `json:"private_key"`
		TokenURI string `json:"token_uri"`
	}
	if err := json.Unmarshal(raw, &account); err != nil {
		return nil, errors.New("signer: the service account file is not JSON")
	}
	block, _ := pem.Decode([]byte(account.Key))
	if block == nil || account.Email == "" || account.TokenURI == "" {
		return nil, errors.New("signer: the service account file lacks an email, key or token_uri")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("signer: the service account key cannot be parsed")
	}
	private, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("signer: the service account key is not RSA")
	}
	now := time.Now()
	claims, err := json.Marshal(map[string]any{
		"iss": account.Email, "scope": kmsScope, "aud": account.TokenURI,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	if err != nil {
		return nil, fmt.Errorf("signer: encode token claim: %w", err)
	}
	unsigned := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) +
		"." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, private, crypto.SHA256, digest[:])
	if err != nil {
		return nil, fmt.Errorf("signer: sign token claim: %w", err)
	}
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {unsigned + "." + base64.RawURLEncoding.EncodeToString(signature)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, account.TokenURI,
		strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("signer: build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req, nil
}
