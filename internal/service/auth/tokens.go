package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"

	"github.com/adrinand/tabclash-api/internal/service"
)

// HashToken returns the SHA-256 hash stored in Postgres for an opaque token.
func HashToken(rawToken string) []byte {
	sum := sha256.Sum256([]byte(rawToken))
	return sum[:]
}

func parseSessionToken(rawToken string) ([]byte, error) {
	if rawToken == "" {
		return nil, service.ErrUnauthenticated
	}
	decoded, err := base64.RawURLEncoding.DecodeString(rawToken)
	if err != nil || len(decoded) != service.SessionTokenBytes {
		return nil, service.ErrUnauthenticated
	}
	return HashToken(rawToken), nil
}

func parseMergeToken(rawToken string) ([]byte, error) {
	if rawToken == "" {
		return nil, fmt.Errorf("%w: missing merge token", service.ErrValidation)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(rawToken)
	if err != nil || len(decoded) != service.SessionTokenBytes {
		return nil, fmt.Errorf("%w: invalid merge token", service.ErrValidation)
	}
	return HashToken(rawToken), nil
}

func generateRawToken(random io.Reader) (string, error) {
	raw := make([]byte, service.SessionTokenBytes)
	if _, err := io.ReadFull(random, raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
