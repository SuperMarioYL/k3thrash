package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The repo's style is v-prefixed on every surface (VERSION, the Go constant, the
// CHANGELOG heading, site.json meta.content_version). These tests are the only
// thing keeping them in lockstep — before v0.4.0 nothing did, so a bump could
// touch one surface and ship a lie on another.
var versionShape = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

func TestVersionShape(t *testing.T) {
	if !versionShape.MatchString(Version) {
		t.Errorf("Version = %q, want a v-prefixed semver (^v\\d+\\.\\d+\\.\\d+$)", Version)
	}
}

func TestVersionMatchesVersionFile(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "VERSION"))
	if err != nil {
		t.Fatalf("read VERSION: %v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != Version {
		t.Errorf("VERSION file = %q, cmd/k3thrash Version = %q — bump both", got, Version)
	}
}

func TestVersionMatchesNewestChangelogHeading(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "CHANGELOG.md"))
	if err != nil {
		t.Fatalf("read CHANGELOG.md: %v", err)
	}
	heading := regexp.MustCompile(`(?m)^## \[(v\d+\.\d+\.\d+)\]`).FindStringSubmatch(string(raw))
	if heading == nil {
		t.Fatal("CHANGELOG.md has no '## [vX.Y.Z]' heading")
	}
	if heading[1] != Version {
		t.Errorf("newest CHANGELOG heading = %q, Version = %q — add the release entry", heading[1], Version)
	}
}

func TestVersionMatchesSiteJSON(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "site.json"))
	if err != nil {
		t.Fatalf("read web/site.json: %v", err)
	}
	var site struct {
		Meta struct {
			ContentVersion string `json:"content_version"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(raw, &site); err != nil {
		t.Fatalf("parse web/site.json: %v", err)
	}
	if site.Meta.ContentVersion != Version {
		t.Errorf("web/site.json meta.content_version = %q, Version = %q — refresh the site", site.Meta.ContentVersion, Version)
	}
}
