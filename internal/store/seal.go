package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Sealer encrypts workspace tokens at rest with AES-256-GCM. The team ID is the additional data, so a sealed
// token copied onto another workspace's row does not open.
type Sealer struct{ aead cipher.AEAD }

// NewSealer takes a 32-byte key, written as 64 hex characters or as base64.
func NewSealer(key string) (*Sealer, error) {
	key = strings.TrimSpace(key)
	var raw []byte
	if b, err := hex.DecodeString(key); err == nil && len(b) == 32 {
		raw = b
	} else if b, err := base64.StdEncoding.DecodeString(key); err == nil && len(b) == 32 {
		raw = b
	} else if b, err := base64.RawURLEncoding.DecodeString(key); err == nil && len(b) == 32 {
		raw = b
	} else {
		return nil, errors.New("TOKEN_KEY must be 32 bytes, as 64 hex characters or base64 (openssl rand -hex 32)")
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

const sealPrefix = "v1:"

// Seal encrypts a token for one team.
func (s *Sealer) Seal(teamID, token string) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := s.aead.Seal(nonce, nonce, []byte(token), []byte(teamID))
	return sealPrefix + base64.StdEncoding.EncodeToString(ct), nil
}

// Open decrypts what Seal wrote.
func (s *Sealer) Open(teamID, sealed string) (string, error) {
	if !strings.HasPrefix(sealed, sealPrefix) {
		return "", errors.New("the stored token is not sealed")
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, sealPrefix))
	if err != nil {
		return "", err
	}
	n := s.aead.NonceSize()
	if len(b) < n {
		return "", errors.New("the stored token is too short")
	}
	pt, err := s.aead.Open(nil, b[:n], b[n:], []byte(teamID))
	if err != nil {
		return "", fmt.Errorf("the stored token does not open with TOKEN_KEY: %w", err)
	}
	return string(pt), nil
}
