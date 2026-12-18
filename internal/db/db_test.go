package db

import (
	"context"
	"testing"
)

func TestOpenRejectsInvalidURL(t *testing.T) {
	if _, err := OpenConnection(context.Background(), "://not-a-valid-url"); err == nil {
		t.Fatal("Open() error = nil, want parse error")
	}
}
