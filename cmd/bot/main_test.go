package main

import (
	"slices"
	"testing"
)

func TestParseAdminIDs(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []int64
	}{
		{" ", nil},
		{"123", []int64{123}},
		{"123, 5000000000", []int64{123, 5000000000}},
	} {
		got, err := parseAdminIDs(tc.raw)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("parseAdminIDs(%q) = %v, %v", tc.raw, got, err)
		}
	}
	for _, raw := range []string{"0", "-100", "123,alice", "123,", "9223372036854775808"} {
		if _, err := parseAdminIDs(raw); err == nil {
			t.Errorf("accepted invalid ID list %q", raw)
		}
	}
}
