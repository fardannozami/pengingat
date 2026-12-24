// Package secret mengenkripsi API key dan token pengguna (AES-256-GCM).
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
)

type Box struct{ aead cipher.AEAD }

func New(b64 string) (*Box, error) {
	key, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(key) != 32 {
		return nil, errors.New("ENCRYPTION_KEY harus 32 byte dalam base64 (openssl rand -base64 32)")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	return &Box{aead}, err
}

// label mengikat ciphertext ke pemilik dan kegunaannya.
func (b *Box) Seal(plain, label string) []byte {
	nonce := make([]byte, b.aead.NonceSize())
	rand.Read(nonce)
	return b.aead.Seal(nonce, nonce, []byte(plain), []byte(label))
}

func (b *Box) Open(data []byte, label string) (string, error) {
	n := b.aead.NonceSize()
	if len(data) < n {
		return "", errors.New("ciphertext terlalu pendek")
	}
	p, err := b.aead.Open(nil, data[:n], data[n:], []byte(label))
	return string(p), err
}

func Token(bytes int) string {
	b := make([]byte, bytes)
	rand.Read(b)
	return hex.EncodeToString(b)
}
