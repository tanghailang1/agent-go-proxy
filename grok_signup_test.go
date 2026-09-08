package main

import (
	"strings"
	"testing"
)

func TestParseGrokSignupResultIgnoresCleanupLogsAfterResult(t *testing.T) {
	out := `[2026-08-25T06:23:47.017Z] state {"name":"grok_logged_in","url":"https://grok.com/"}
{
  "ok": true,
  "email": "samanthaporter19870612@outlook.com",
  "first": "Samanthaporter",
  "last": "Chou",
  "password": "Groknvucxb!786159",
  "logDir": "/tmp/grok_signup",
  "finalUrl": "https://grok.com/",
  "state": "grok_logged_in"
}
[2026-08-25T06:23:47.052Z] chrome.kill {"pid":"44247"}
[2026-08-25T06:23:47.054Z] end {"logDir":"/tmp/grok_signup"}
`
	got, ok := parseGrokSignupResult(out)
	if !ok {
		t.Fatal("expected successful Grok signup result to be parsed")
	}
	if got.Email != "samanthaporter19870612@outlook.com" || got.Password != "Groknvucxb!786159" || got.State != "grok_logged_in" {
		t.Fatalf("unexpected parsed result: %+v", got)
	}
}

func TestParseGrokSignupResultExistingAccount(t *testing.T) {
	out := `[2026-08-25T07:00:00.000Z] state {"name":"existing_account","url":"https://accounts.x.ai/sign-up?redirect=grok-com"}
{
  "ok": true,
  "email": "already@outlook.com",
  "first": "Already",
  "last": "User",
  "password": "",
  "existing": true,
  "logDir": "/tmp/grok_signup",
  "finalUrl": "https://accounts.x.ai/sign-up?redirect=grok-com",
  "state": "existing_account"
}
[2026-08-25T07:00:01.000Z] chrome.kill {"pid":"1"}
`
	got, ok := parseGrokSignupResult(out)
	if !ok {
		t.Fatal("expected existing-account Grok signup result to be parsed")
	}
	if !got.Existing || got.State != "existing_account" || got.Password != "" {
		t.Fatalf("unexpected parsed result: %+v", got)
	}
}

func TestExtractGrokSignupErrorFiltersNodeVersion(t *testing.T) {
	nodeCrashLog := `node:internal/modules/cjs/loader:1386
  throw err;
  ^

Error: Cannot find module '/Users/chenxy/codex_home/test/skills/grok-signup-automation/scripts/grok_signup.js'
    at Module._resolveFilename (node:internal/modules/cjs/loader:1383:15)
    at defaultResolveImpl (node:internal/modules/cjs/loader:1025:19)
    at resolveForCJSWithHooks (node:internal/modules/cjs/loader:1030:22)
    at Module._load (node:internal/modules/cjs/loader:1192:37)
    at TracingChannel.traceSync (node:diagnostics_channel:328:14)
    at wrapModuleLoad (node:internal/modules/cjs/loader:237:24)
    at Function.executeUserEntryPoint [as runMain] (node:internal/modules/run_main:171:5)
    at node:internal/main/run_main_module:36:49 {
  code: 'MODULE_NOT_FOUND',
  requireStack: []
}

Node.js v22.22.1
`
	got := extractGrokSignupError(nodeCrashLog, nil)
	expected := "Error: Cannot find module '/Users/chenxy/codex_home/test/skills/grok-signup-automation/scripts/grok_signup.js'"
	if got != expected {
		t.Fatalf("expected %q, got %q", expected, got)
	}
}

func TestDefaultGrokSignupScriptFindsProjectFile(t *testing.T) {
	path := defaultGrokSignupScript()
	if path == "" {
		t.Fatal("expected non-empty script path")
	}
	if !strings.HasSuffix(path, "grok_signup.js") {
		t.Fatalf("expected path ending with grok_signup.js, got %s", path)
	}
}

