// Package identity manages device Ed25519 keys, mutual-TLS 1.3 certificates,
// and signed pairing tickets for zero-CA end-to-end encrypted P2P sessions.
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// ALPNProtocol is the TLS ALPN identifier for AltDrive QUIC and relay sessions.
	ALPNProtocol = "altdrive/1"
	// TicketPrefix is the URI prefix for copy-pasteable pairing tickets.
	TicketPrefix = "altdrive://pair/"
)

// Identity holds this device's persistent Ed25519 keypair and derived fingerprint.
type Identity struct {
	Private ed25519.PrivateKey
	Public  ed25519.PublicKey
	ID      string // Stable short device fingerprint, e.g. "ad1_..."
}

// Generate creates a brand-new Ed25519 device identity.
func Generate() (*Identity, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("identity: generate key: %w", err)
	}
	return &Identity{
		Private: priv,
		Public:  pub,
		ID:      Fingerprint(pub),
	}, nil
}

// LoadOrCreate loads an existing PEM-encoded Ed25519 private key from path,
// or generates and saves a new one (0600 permissions) if it does not exist.
func LoadOrCreate(path string) (*Identity, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		block, _ := pem.Decode(data)
		if block == nil || block.Type != "ALTDRIVE ED25519 PRIVATE KEY" {
			return nil, fmt.Errorf("identity: invalid key file %s", path)
		}
		if len(block.Bytes) != ed25519.PrivateKeySize {
			return nil, fmt.Errorf("identity: unexpected key length %d", len(block.Bytes))
		}
		priv := ed25519.PrivateKey(block.Bytes)
		pub := priv.Public().(ed25519.PublicKey)
		return &Identity{Private: priv, Public: pub, ID: Fingerprint(pub)}, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}

	id, err := Generate()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "ALTDRIVE ED25519 PRIVATE KEY",
		Bytes: []byte(id.Private),
	})
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		return nil, err
	}
	return id, nil
}

// Fingerprint returns a human-readable, collision-resistant device ID derived
// from the Ed25519 public key.
func Fingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:15])
	return "ad1_" + strings.ToLower(enc)
}

// EncodePubKey encodes an Ed25519 public key as raw base64url.
func EncodePubKey(pub ed25519.PublicKey) string {
	return base64.RawURLEncoding.EncodeToString(pub)
}

// DecodePubKey parses a raw base64url-encoded Ed25519 public key.
func DecodePubKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, fmt.Errorf("identity: decode pubkey: %w", err)
	}
	if len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("identity: invalid pubkey length %d", len(b))
	}
	return ed25519.PublicKey(b), nil
}

// SelfSignedCert mints an ephemeral X.509 certificate binding this device's
// Ed25519 public key for mutual TLS 1.3 handshakes.
func (id *Identity) SelfSignedCert() (tls.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now().Add(-5 * time.Minute)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: id.ID},
		NotBefore:             now,
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:     []string{id.ID + ".altdrive.local"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, id.Public, id.Private)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("identity: create cert: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  id.Private,
		Leaf:        leaf,
	}, nil
}

// PeerAuthorizer decides whether a peer with the given verified Ed25519 public
// key is allowed to connect.
type PeerAuthorizer func(pub ed25519.PublicKey) bool

// ServerTLSConfig returns a TLS 1.3 server config requiring client certificates
// whose Ed25519 public key is verified by allow (if non-nil).
func (id *Identity) ServerTLSConfig(allow PeerAuthorizer) (*tls.Config, error) {
	cert, err := id.SelfSignedCert()
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		ClientAuth:   tls.RequireAnyClientCert,
		NextProtos:   []string{ALPNProtocol},
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			pub, err := ExtractPeerPubKey(rawCerts)
			if err != nil {
				return err
			}
			if allow != nil && !allow(pub) {
				return fmt.Errorf("identity: peer %s is not authorized", Fingerprint(pub))
			}
			return nil
		},
	}, nil
}

// ClientTLSConfig returns a TLS 1.3 client config pinning the expected server
// Ed25519 public key (if non-nil) and presenting this device's own certificate.
func (id *Identity) ClientTLSConfig(expectedServer ed25519.PublicKey) (*tls.Config, error) {
	cert, err := id.SelfSignedCert()
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{cert},
		InsecureSkipVerify: true, // Verified via VerifyPeerCertificate pinning exact Ed25519 key
		NextProtos:         []string{ALPNProtocol},
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			pub, err := ExtractPeerPubKey(rawCerts)
			if err != nil {
				return err
			}
			if len(expectedServer) > 0 && !pub.Equal(expectedServer) {
				return fmt.Errorf("identity: peer key mismatch (got %s, want %s)", Fingerprint(pub), Fingerprint(expectedServer))
			}
			return nil
		},
	}, nil
}

// ExtractPeerPubKey extracts and validates the Ed25519 public key from a TLS
// peer certificate chain.
func ExtractPeerPubKey(rawCerts [][]byte) (ed25519.PublicKey, error) {
	if len(rawCerts) == 0 {
		return nil, errors.New("identity: peer presented no certificate")
	}
	cert, err := x509.ParseCertificate(rawCerts[0])
	if err != nil {
		return nil, fmt.Errorf("identity: parse peer cert: %w", err)
	}
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("identity: peer certificate is not Ed25519")
	}
	// Verify self-signature so a peer cannot substitute an arbitrary public key
	// into an unsigned cert without proving possession (TLS 1.3 CertificateVerify
	// also proves possession of the private key).
	if err := cert.CheckSignatureFrom(cert); err != nil {
		return nil, fmt.Errorf("identity: invalid peer cert self-signature: %w", err)
	}
	return pub, nil
}

// RelayInfo describes an optional AltEngine ChannelStream fallback tunnel.
type RelayInfo struct {
	WSEndpoint string   `json:"ws_endpoint"`
	StreamID   string   `json:"stream_id"`
	Token      string   `json:"token"`
	Protocols  []string `json:"protocols,omitempty"`
}

// SignalInfo describes an optional AltEngine Channel signaling room used to
// coordinate simultaneous QUIC UDP hole-punching through NAT routers.
type SignalInfo struct {
	URL        string   `json:"url,omitempty"`         // Deployed AltEngine Signaling Function URL (mints short-lived WS tokens)
	Room       string   `json:"room"`                  // Channel room name (e.g. "sig:<hex>")
	WSEndpoint string   `json:"ws_endpoint,omitempty"` // Direct AltEngine Channel WS endpoint (when BYO API key minted the token)
	Protocols  []string `json:"protocols,omitempty"`   // Subprotocols carrying the room-scoped WS JWT
}

// PairingTicket is a signed, copy-pasteable share invitation (`altdrive://pair/...`).
type PairingTicket struct {
	Version    int         `json:"v"`
	ShareID    string      `json:"share_id"`
	ShareName  string      `json:"share_name"`
	HostPubKey string      `json:"host_pub"`
	Endpoints  []string    `json:"endpoints,omitempty"` // Direct UDP host:port candidates (LAN + STUN)
	Signal     *SignalInfo `json:"signal,omitempty"`    // Optional AltEngine Channel signaling for UDP hole punching
	Relay      *RelayInfo  `json:"relay,omitempty"`     // Optional AltEngine ChannelStream fallback
	ReadOnly   bool        `json:"ro,omitempty"`
	IssuedAt   int64       `json:"iat"`
	ExpiresAt  int64       `json:"exp,omitempty"`
	Sig        string      `json:"sig,omitempty"`
}

func (t PairingTicket) signingPayload() ([]byte, error) {
	copyT := t
	copyT.Sig = ""
	return json.Marshal(copyT)
}

// Sign signs the pairing ticket using the host's Ed25519 private key.
func (id *Identity) SignTicket(t PairingTicket) (string, error) {
	t.Version = 1
	t.HostPubKey = EncodePubKey(id.Public)
	if t.IssuedAt == 0 {
		t.IssuedAt = time.Now().Unix()
	}
	payload, err := t.signingPayload()
	if err != nil {
		return "", err
	}
	sig := ed25519.Sign(id.Private, payload)
	t.Sig = base64.RawURLEncoding.EncodeToString(sig)
	raw, err := json.Marshal(t)
	if err != nil {
		return "", err
	}
	return TicketPrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// ParseAndVerifyTicket decodes and cryptographically verifies an `altdrive://pair/...` URI.
func ParseAndVerifyTicket(uri string) (*PairingTicket, ed25519.PublicKey, error) {
	trimmed := strings.TrimSpace(uri)
	if !strings.HasPrefix(trimmed, TicketPrefix) {
		return nil, nil, fmt.Errorf("identity: ticket must start with %s", TicketPrefix)
	}
	encoded := strings.TrimPrefix(trimmed, TicketPrefix)
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, nil, fmt.Errorf("identity: decode ticket: %w", err)
	}
	var t PairingTicket
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, nil, fmt.Errorf("identity: unmarshal ticket: %w", err)
	}
	if t.Version != 1 || t.ShareID == "" || t.HostPubKey == "" || t.Sig == "" {
		return nil, nil, errors.New("identity: malformed pairing ticket")
	}
	if t.ExpiresAt > 0 && time.Now().Unix() > t.ExpiresAt {
		return nil, nil, errors.New("identity: pairing ticket expired")
	}
	pub, err := DecodePubKey(t.HostPubKey)
	if err != nil {
		return nil, nil, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(t.Sig)
	if err != nil {
		return nil, nil, fmt.Errorf("identity: decode ticket sig: %w", err)
	}
	payload, err := t.signingPayload()
	if err != nil {
		return nil, nil, err
	}
	if !ed25519.Verify(pub, payload, sig) {
		return nil, nil, errors.New("identity: invalid pairing ticket signature")
	}
	return &t, pub, nil
}
