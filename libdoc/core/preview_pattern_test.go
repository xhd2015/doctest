package core

import "testing"

func TestMatchImportPattern(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		// exact
		{"github.com/shopspring/decimal", "github.com/shopspring/decimal", true},
		{"github.com/shopspring/decimal", "github.com/shopspring/decimal/v2", false},

		// single-element wildcard
		{"foo/*", "foo/bar", true},
		{"foo/*", "foo/bar/baz", false},
		{"foo/*", "foo", false},
		{"github.com/*/decimal", "github.com/shopspring/decimal", true},
		{"github.com/*/decimal", "github.com/a/b/decimal", false},

		// deep wildcard, including zero elements
		{"foo/**", "foo", true},
		{"foo/**", "foo/bar", true},
		{"foo/**", "foo/a/b/c", true},
		{"foo/**", "foobar", false},
		{"a/**/z", "a/z", true},
		{"a/**/z", "a/b/z", true},
		{"a/**/z", "a/b/c/z", true},
		{"a/**/z", "a/b/c", false},

		// `**` alone
		{"**", "anything.at/all", true},

		// empty pattern must not whitelist everything
		{"", "foo/bar", false},
		{"   ", "foo/bar", false},

		// glob inside one element
		{"foo/bar*", "foo/barbaz", true},
		{"foo/bar*", "foo/bar", true},
		{"foo/bar*", "foo/baz", false},
		{"foo/*bar", "foo/xbar", true},
		{"foo/*bar", "foo/barx", false},
		{"foo/*bar*", "foo/xbary", true},
	}
	for _, tc := range cases {
		if got := MatchImportPattern(tc.pattern, tc.path); got != tc.want {
			t.Errorf("MatchImportPattern(%q, %q) = %v, want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
}

func TestMatchAnyImportPattern(t *testing.T) {
	patterns := []string{
		"github.com/shopspring/decimal",
		"example.com/proj/datamock/**",
	}
	for _, path := range []string{
		"github.com/shopspring/decimal",
		"example.com/proj/datamock",
		"example.com/proj/datamock/txn",
		"example.com/proj/datamock/types",
	} {
		if !MatchAnyImportPattern(patterns, path) {
			t.Errorf("%q should be whitelisted", path)
		}
	}
	for _, path := range []string{
		"github.com/shopspring/decimal2",
		"example.com/proj/datamockx",
		"somewhere/else",
	} {
		if MatchAnyImportPattern(patterns, path) {
			t.Errorf("%q should not be whitelisted", path)
		}
	}
	if MatchAnyImportPattern(nil, "anything") {
		t.Error("no patterns must whitelist nothing")
	}
}

// TestRealWhitelistMatchesProjectImports checks the whitelist shape a real
// project needs, so a typo in a `**` position is caught by a test rather than by
// a preview that silently stubs a package it needs.
func TestRealWhitelistMatchesProjectImports(t *testing.T) {
	patterns := []string{
		"github.com/shopspring/decimal",
		"github.com/golang/protobuf/proto",
		"example.com/proj/datamock/**",
		"example.com/proj/jwt_hmac",
		"example.com/proj/protobuf3/**",
	}
	needed := []string{
		"github.com/shopspring/decimal",
		"github.com/golang/protobuf/proto",
		"example.com/proj/datamock/txn",
		"example.com/proj/datamock/types",
		"example.com/proj/jwt_hmac",
		"example.com/proj/protobuf3/spl_disburse_service",
		"example.com/proj/protobuf3/spl_product_center",
	}
	for _, p := range needed {
		if !MatchAnyImportPattern(patterns, p) {
			t.Errorf("whitelist misses a package a Setup needs: %s", p)
		}
	}
	// The heavy packages must NOT be whitelisted: they are what a preview stubs.
	for _, p := range []string{
		"example.com/proj/test/mock/adapter",
		"example.com/proj/src/biz/order",
		"example.com/proj/test/mock/setup",
	} {
		if MatchAnyImportPattern(patterns, p) {
			t.Errorf("%s must stay stubbed", p)
		}
	}
}
