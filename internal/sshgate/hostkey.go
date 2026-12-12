package sshgate

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/crypto/ssh"
)

// LoadOrGenerateHostKey loads an SSH private host key from path, or generates
// a new Ed25519 host key at path with 0600 permissions if it does not exist.
func LoadOrGenerateHostKey(path string) (ssh.Signer, error) {
	if path == "" {
		return nil, errors.New("sshgate: host key path is empty")
	}

	pemBytes, err := os.ReadFile(path)
	if err == nil {
		signer, parseErr := ssh.ParsePrivateKey(pemBytes)
		if parseErr != nil {
			return nil, fmt.Errorf("sshgate: parse host key %s: %w", path, parseErr)
		}
		return signer, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("sshgate: read host key %s: %w", path, err)
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("sshgate: generate ed25519 host key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return nil, fmt.Errorf("sshgate: marshal host key: %w", err)
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			return nil, fmt.Errorf("sshgate: create host key directory %s: %w", dir, mkErr)
		}
	}
	encoded := pem.EncodeToMemory(block)
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return nil, fmt.Errorf("sshgate: write host key %s: %w", path, err)
	}
	return ssh.NewSignerFromKey(priv)
}

// LoadAuthorizedKeys parses an OpenSSH authorized_keys file into a lookup set
// keyed by string(pubKey.Marshal()).
func LoadAuthorizedKeys(path string) (map[string]struct{}, error) {
	if path == "" {
		return nil, errors.New("sshgate: authorized_keys path is empty")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("sshgate: read authorized_keys %s: %w", path, err)
	}

	keys := make(map[string]struct{})
	rest := bytes.TrimSpace(data)
	for len(rest) > 0 {
		pub, _, _, next, err := ssh.ParseAuthorizedKey(rest)
		if err != nil {
			return nil, fmt.Errorf("sshgate: parse authorized_keys %s: %w", path, err)
		}
		keys[string(pub.Marshal())] = struct{}{}
		rest = bytes.TrimSpace(next)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("sshgate: no keys found in %s", path)
	}
	return keys, nil
}
