package main

import (
	"strings"
	"testing"
)

func TestGrokLoginURLPathIgnoresQuery(t *testing.T) {
	got := grokLoginURLPath("https://accounts.x.ai/oauth2/consent?client_id=b1a00492-073a-47ea-816f-4c329264a828")
	if got != "/oauth2/consent" {
		t.Fatalf("path = %q", got)
	}
}

func TestGrokConsentStateSupportsFormlessConsentPage(t *testing.T) {
	for _, want := range []string{
		"new URLSearchParams(location.search).get('client_id')",
		"hasConsentForm:!!oauthForm ||",
		"location.pathname.toLowerCase()==='/oauth2/consent'",
		"consentButtonCount:formButtons.length || consentButtons.length",
	} {
		if !strings.Contains(grokPageStateJS, want) {
			t.Fatalf("grokPageStateJS missing %q", want)
		}
	}
}
