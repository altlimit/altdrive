// Package cloud integrates optional AltEngine platform services:
//   - AltEngine Channels Binary Streams (/v1/channel/:instance/streams) for NAT relay fallback
//   - AltEngine Blob (/v1/blob/:instance) for client-side E2EE backups & offline hydration
package cloud

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/altlimit/altdrive/internal/identity"
)

// Config holds optional AltEngine Cloud (or self-hosted `altengine dev`) credentials.
type Config struct {
	BaseURL         string `json:"base_url"`             // e.g. "https://api.altengine.net" or "http://127.0.0.1:9191"
	APIKey          string `json:"api_key"`              // Org API key (BYO-Key / Pro tier)
	ChannelInstance string `json:"channel_instance"`     // Channel instance name for signaling & binary stream relay
	BlobInstance    string `json:"blob_instance"`        // Blob instance name for E2EE backups & offline mounts
	SignalURL       string `json:"signal_url,omitempty"` // Deployed AltEngine Signaling Function URL (for zero-API-key NAT hole-punching)
}

// Enabled reports whether a base URL and API key are configured.
func (c Config) Enabled() bool {
	return strings.TrimSpace(c.BaseURL) != "" && strings.TrimSpace(c.APIKey) != ""
}

// Client talks to AltEngine's /v1/channel and /v1/blob REST APIs.
type Client struct {
	cfg  Config
	http *http.Client
}

func NewClient(cfg Config) *Client {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.altengine.net"
	}
	return &Client{
		cfg:  cfg,
		http: &http.Client{Timeout: 30 * time.Second},
	}
}

// StreamSession is the response from POST /v1/channel/:instance/streams.
type StreamSession struct {
	StreamID      string   `json:"stream_id"`
	ExpiresAt     int64    `json:"expires_at"`
	MaxPeers      int      `json:"max_peers"`
	MaxFrameBytes int      `json:"max_frame_bytes"`
	WSEndpoint    string   `json:"ws_endpoint"`
	HostToken     string   `json:"host_token"`
	PeerToken     string   `json:"peer_token"`
	HostProtocols []string `json:"host_protocols"`
	PeerProtocols []string `json:"peer_protocols"`
}

func (s *StreamSession) HostRelayInfo() identity.RelayInfo {
	return identity.RelayInfo{
		WSEndpoint: s.WSEndpoint,
		StreamID:   s.StreamID,
		Token:      s.HostToken,
		Protocols:  s.HostProtocols,
	}
}

func (s *StreamSession) PeerRelayInfo() identity.RelayInfo {
	return identity.RelayInfo{
		WSEndpoint: s.WSEndpoint,
		StreamID:   s.StreamID,
		Token:      s.PeerToken,
		Protocols:  s.PeerProtocols,
	}
}

// ChannelTokenResponse is returned by POST /v1/channel/:instance/tokens.
type ChannelTokenResponse struct {
	Token      string   `json:"token"`
	ExpiresAt  int64    `json:"expires_at"`
	Channels   []string `json:"channels"`
	WSEndpoint string   `json:"ws_endpoint"`
	Protocols  []string `json:"protocols"`
	WSURL      string   `json:"ws_url,omitempty"`
}

// CreateChannelToken mints a short-lived ws-publishable token for a signaling room
// on the configured AltEngine Channel instance (used by BYO-AltEngine-Channel users).
func (c *Client) CreateChannelToken(ctx context.Context, room string, ttlSeconds int) (*ChannelTokenResponse, error) {
	if c.cfg.ChannelInstance == "" {
		return nil, errors.New("cloud: channel_instance is not configured")
	}
	if ttlSeconds <= 0 {
		ttlSeconds = 3600
	}
	var out ChannelTokenResponse
	endpoint := fmt.Sprintf("%s/v1/channel/%s/tokens", strings.TrimRight(c.cfg.BaseURL, "/"), url.PathEscape(c.cfg.ChannelInstance))
	if err := c.doJSON(ctx, http.MethodPost, endpoint, map[string]any{
		"channels":    []string{room},
		"publish":     "ws",
		"ttl_seconds": ttlSeconds,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateRelayStream mints a paired host/peer AltEngine ChannelStream binary relay session.
func (c *Client) CreateRelayStream(ctx context.Context, streamID string, ttlSeconds int, maxPeers int) (*StreamSession, error) {
	if c.cfg.ChannelInstance == "" {
		return nil, errors.New("cloud: channel_instance is not configured")
	}
	body := map[string]any{}
	if streamID != "" {
		body["stream_id"] = streamID
	}
	if ttlSeconds > 0 {
		body["ttl_seconds"] = ttlSeconds
	}
	if maxPeers > 0 {
		body["max_peers"] = maxPeers
	}
	var out StreamSession
	endpoint := fmt.Sprintf("%s/v1/channel/%s/streams", strings.TrimRight(c.cfg.BaseURL, "/"), url.PathEscape(c.cfg.ChannelInstance))
	if err := c.doJSON(ctx, http.MethodPost, endpoint, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// EncryptedBlobRef references an AES-256-GCM encrypted backup chunk stored in AltEngine Blob (R2).
type EncryptedBlobRef struct {
	BlobID    string `json:"blob_id"`
	Name      string `json:"name"`
	PlainSize int64  `json:"plain_size"`
	CipherLen int64  `json:"cipher_len"`
}

// UploadEncryptedChunk encrypts plaintext locally with AES-256-GCM (zero-knowledge:
// AltEngine only ever receives ciphertext) and PUTs directly to R2 via AltEngine Blob's
// two-step presigned upload endpoint.
func (c *Client) UploadEncryptedChunk(ctx context.Context, name string, key32 []byte, plaintext []byte) (*EncryptedBlobRef, error) {
	if c.cfg.BlobInstance == "" {
		return nil, errors.New("cloud: blob_instance is not configured")
	}
	ciphertext, err := encryptAESGCM(key32, plaintext)
	if err != nil {
		return nil, err
	}

	var minted struct {
		ID        string `json:"id"`
		UploadURL string `json:"upload_url"`
	}
	endpoint := fmt.Sprintf("%s/v1/blob/%s/uploads", strings.TrimRight(c.cfg.BaseURL, "/"), url.PathEscape(c.cfg.BlobInstance))
	err = c.doJSON(ctx, http.MethodPost, endpoint, map[string]any{
		"name":         name,
		"size":         len(ciphertext),
		"content_type": "application/octet-stream",
		"public":       false,
	}, &minted)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, minted.UploadURL, bytes.NewReader(ciphertext))
	if err != nil {
		return nil, err
	}
	req.ContentLength = int64(len(ciphertext))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cloud: put encrypted chunk: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("cloud: put encrypted chunk HTTP %d: %s", resp.StatusCode, string(msg))
	}

	return &EncryptedBlobRef{
		BlobID:    minted.ID,
		Name:      name,
		PlainSize: int64(len(plaintext)),
		CipherLen: int64(len(ciphertext)),
	}, nil
}

// DownloadEncryptedChunk fetches a short-lived presigned R2 download URL from
// AltEngine Blob, downloads the ciphertext directly from R2, and decrypts it locally.
func (c *Client) DownloadEncryptedChunk(ctx context.Context, blobID string, key32 []byte) ([]byte, error) {
	if c.cfg.BlobInstance == "" {
		return nil, errors.New("cloud: blob_instance is not configured")
	}
	var meta struct {
		DownloadURL string `json:"download_url"`
	}
	endpoint := fmt.Sprintf("%s/v1/blob/%s/%s", strings.TrimRight(c.cfg.BaseURL, "/"), url.PathEscape(c.cfg.BlobInstance), url.PathEscape(blobID))
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &meta); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, meta.DownloadURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("cloud: download blob HTTP %d", resp.StatusCode)
	}
	ciphertext, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return decryptAESGCM(key32, ciphertext)
}

func (c *Client) doJSON(ctx context.Context, method, endpoint string, body any, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("cloud: %s %s HTTP %d: %s", method, endpoint, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func encryptAESGCM(key32, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key32)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plaintext, nil), nil
}

func decryptAESGCM(key32, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key32)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ns := gcm.NonceSize()
	if len(ciphertext) < ns {
		return nil, errors.New("cloud: ciphertext too short")
	}
	return gcm.Open(nil, ciphertext[:ns], ciphertext[ns:], nil)
}
