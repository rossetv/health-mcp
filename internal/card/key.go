package card

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

const keyFile = "card.key"

// LoadOrCreateKey reads the signing key in dir, and makes one there if there is none.
func LoadOrCreateKey(dir string) (*ecdsa.PrivateKey, error) {
	path := filepath.Join(dir, keyFile)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		key, err := createKey(path)
		if errors.Is(err, fs.ErrExist) {
			// Another start made one first, and that one counts.
			return LoadOrCreateKey(dir)
		}
		return key, err
	}
	if err != nil {
		return nil, err
	}
	// A key that cannot be read is reported, never replaced.
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("card: the key file holds no key")
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	if key.Curve != elliptic.P256() {
		return nil, errors.New("card: the key is not a P-256 key")
	}
	return key, nil
}

func createKey(path string) (*ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	// Written aside and linked, so that a stop half way leaves no broken key and the first key stays. CreateTemp makes it 0600.
	f, err := os.CreateTemp(filepath.Dir(path), keyFile+".*")
	if err != nil {
		return nil, err
	}
	// The key is kept under its own name by then.
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	if err := pem.Encode(f, &pem.Block{Type: "EC PRIVATE KEY", Bytes: der}); err != nil {
		return nil, err
	}
	if err := f.Sync(); err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return key, os.Link(f.Name(), path)
}
