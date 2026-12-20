package storage

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestURL(t *testing.T) {
	s := &Storage{bucket: "optima-images", publicURL: "http://localhost:9000/"}
	want := "http://localhost:9000/optima-images/products/1/a.jpg"
	if got := s.URL("products/1/a.jpg"); got != want {
		t.Errorf("URL = %q, want %q", got, want)
	}
}

func TestPublicReadPolicyAllowsOnlyDownload(t *testing.T) {
	p := publicReadPolicy("optima-images")
	if !json.Valid([]byte(p)) {
		t.Fatalf("policy is not valid JSON: %s", p)
	}
	if !strings.Contains(p, `"s3:GetObject"`) || !strings.Contains(p, "arn:aws:s3:::optima-images/*") {
		t.Errorf("policy must allow GetObject on the bucket's objects: %s", p)
	}
	for _, forbidden := range []string{"ListBucket", "PutObject", "DeleteObject", `"s3:*"`} {
		if strings.Contains(p, forbidden) {
			t.Errorf("policy must not contain %s: %s", forbidden, p)
		}
	}
}
