package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"strings"
)

// Encryptor holds an RSA private key. The zero value has none: call Generate
// or LoadPEM first.
type Encryptor struct {
	key *rsa.PrivateKey
}

// Generate makes a new 2048-bit key.
func (e *Encryptor) Generate() error {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err == nil {
		e.key = key
	}
	return err
}

// LoadPEM reads a PKCS#1 "RSA PRIVATE KEY" block, as PrivateKeyPEM writes.
func (e *Encryptor) LoadPEM(pemText string) error {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return errors.New("auth: no PEM block")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return err
	}
	e.key = key
	return nil
}

// PublicKeyPEM is the PKCS#1 "RSA PUBLIC KEY" block to hand to the browser,
// without a trailing newline (the browser import refuses one).
func (e *Encryptor) PublicKeyPEM() (string, error) {
	if e.key == nil {
		return "", errors.New("auth: encryptor has no key")
	}
	return strings.TrimSuffix(string(pem.EncodeToMemory(&pem.Block{
		Type: "RSA PUBLIC KEY", Bytes: x509.MarshalPKCS1PublicKey(&e.key.PublicKey),
	})), "\n"), nil
}

// PrivateKeyPEM is the key to keep in a file (chmod 600), so a restart keeps
// the browser's public key valid.
func (e *Encryptor) PrivateKeyPEM() (string, error) {
	if e.key == nil {
		return "", errors.New("auth: encryptor has no key")
	}
	return strings.TrimSuffix(string(pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(e.key),
	})), "\n"), nil
}

// Encrypt does what the browser does: base64 the text, encrypt it with
// RSA-OAEP SHA-256, base64 the result.
func (e *Encryptor) Encrypt(plain []byte) (string, error) {
	if e.key == nil {
		return "", errors.New("auth: encryptor has no key")
	}
	inner := base64.StdEncoding.EncodeToString(plain)
	cipher, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, &e.key.PublicKey, []byte(inner), nil)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(cipher), nil
}

// Decrypt reverses Encrypt.
func (e *Encryptor) Decrypt(ciphertext string) (string, error) {
	if e.key == nil {
		return "", errors.New("auth: encryptor has no key")
	}
	cipher, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", err
	}
	inner, err := rsa.DecryptOAEP(sha256.New(), rand.Reader, e.key, cipher, nil)
	if err != nil {
		return "", err
	}
	plain, err := base64.StdEncoding.DecodeString(string(inner))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
