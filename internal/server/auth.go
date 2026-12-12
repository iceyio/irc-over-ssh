package server

import (
	"bufio"
	"crypto/subtle"
	"fmt"
	"os"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// Authenticator validates client credentials during IRC registration.
type Authenticator struct {
	serverPassword string
	users          map[string][]byte
}

// NewAuthenticator builds an Authenticator from an optional shared server password
// and optional per-user bcrypt hashes.
func NewAuthenticator(serverPassword string, users map[string]string) (*Authenticator, error) {
	a := &Authenticator{
		serverPassword: serverPassword,
	}
	if len(users) > 0 {
		a.users = make(map[string][]byte, len(users))
		for u, hash := range users {
			name := strings.ToLower(strings.TrimSpace(u))
			if name == "" || hash == "" {
				return nil, fmt.Errorf("auth: invalid empty user or hash")
			}
			a.users[name] = []byte(hash)
		}
	}
	return a, nil
}

// LoadUsersFile reads "username:bcrypt_hash" entries from path.
// Blank lines and lines starting with '#' are ignored.
func LoadUsersFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	users := make(map[string]string)
	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		user, hash, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("users file %s:%d: expected username:hash", path, lineNo)
		}
		user = strings.ToLower(strings.TrimSpace(user))
		hash = strings.TrimSpace(hash)
		if user == "" || hash == "" {
			return nil, fmt.Errorf("users file %s:%d: empty username or hash", path, lineNo)
		}
		users[user] = hash
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return users, nil
}

// HashPassword generates a bcrypt hash suitable for a users file.
func HashPassword(plain string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Enabled reports whether authentication is required for new connections.
func (a *Authenticator) Enabled() bool {
	return len(a.users) > 0 || a.serverPassword != ""
}

// Authenticate verifies username/pass against configured users or server password.
func (a *Authenticator) Authenticate(username, pass string) bool {
	if len(a.users) > 0 {
		if pass == "" {
			return false
		}
		if hash, ok := a.users[strings.ToLower(username)]; ok {
			if bcrypt.CompareHashAndPassword(hash, []byte(pass)) == nil {
				return true
			}
		}
		if u, p, ok := strings.Cut(pass, ":"); ok {
			if hash, exists := a.users[strings.ToLower(u)]; exists {
				if bcrypt.CompareHashAndPassword(hash, []byte(p)) == nil {
					return true
				}
			}
		}
		return false
	}

	if a.serverPassword != "" {
		return subtle.ConstantTimeCompare([]byte(pass), []byte(a.serverPassword)) == 1
	}

	return true
}
