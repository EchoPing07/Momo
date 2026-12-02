package qq

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"strings"
)

// DeriveEd25519Keys derives the deterministic Ed25519 key pair from the QQ Bot ClientSecret (AppSecret).
// Per official QQ Bot Webhook docs: repeat secret until length >= ed25519.SeedSize (32), then take first 32 bytes.
func DeriveEd25519Keys(clientSecret string) (ed25519.PublicKey, ed25519.PrivateKey, error) {
	if clientSecret == "" {
		return nil, nil, errors.New("qq client_secret is empty")
	}
	seed := clientSecret
	for len(seed) < ed25519.SeedSize {
		seed = strings.Repeat(seed, 2)
	}
	seed = seed[:ed25519.SeedSize]
	pub, priv, err := ed25519.GenerateKey(strings.NewReader(seed))
	if err != nil {
		return nil, nil, err
	}
	return pub, priv, nil
}

// SignCallbackValidation signs an OpCode 13 Webhook callback validation challenge.
// Message bytes are event_ts + plain_token, returned as lowercase hex.
func SignCallbackValidation(clientSecret, eventTS, plainToken string) (string, error) {
	_, priv, err := DeriveEd25519Keys(clientSecret)
	if err != nil {
		return "", err
	}
	var msg bytes.Buffer
	msg.WriteString(eventTS)
	msg.WriteString(plainToken)
	sig := ed25519.Sign(priv, msg.Bytes())
	return hex.EncodeToString(sig), nil
}

// VerifyWebhookSignature verifies QQ Open Platform's X-Signature-Ed25519 header over (timestamp + body).
func VerifyWebhookSignature(clientSecret, timestamp, sigHex string, body []byte) bool {
	if clientSecret == "" || timestamp == "" || sigHex == "" {
		return false
	}
	sig, err := hex.DecodeString(strings.TrimSpace(sigHex))
	if err != nil {
		return false
	}
	if len(sig) != ed25519.SignatureSize || sig[63]&224 != 0 {
		return false
	}
	pub, _, err := DeriveEd25519Keys(clientSecret)
	if err != nil {
		return false
	}
	var msg bytes.Buffer
	msg.Grow(len(timestamp) + len(body))
	msg.WriteString(timestamp)
	msg.Write(body)
	return ed25519.Verify(pub, msg.Bytes(), sig)
}
