package service

import (
	"errors"
	"testing"

	"github.com/adrinand/tabclash-api/internal/service/policy"
)

func TestPolicyError(t *testing.T) {
	tests := []struct {
		name     string
		decision policy.Decision
		want     error
	}{
		{name: "allowed", decision: policy.Allow(), want: nil},
		{name: "unauthenticated", decision: policy.Deny(policy.DenyUnauthenticated), want: ErrUnauthenticated},
		{name: "not found", decision: policy.Deny(policy.DenyNotFound), want: ErrNotFound},
		{name: "forbidden", decision: policy.Deny(policy.DenyForbidden), want: ErrForbidden},
		{name: "zero decision", decision: policy.Decision{}, want: ErrForbidden},
		{name: "unknown reason", decision: policy.Deny(policy.DenyReason(99)), want: ErrForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := PolicyError(tt.decision)
			if tt.want == nil {
				if err != nil {
					t.Fatalf("PolicyError() = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("PolicyError() = %v, want %v", err, tt.want)
			}
		})
	}
}
