package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	versionRepository     = "tanghailang1/agent-go-proxy"
	codexRepository       = "openai/codex"
	codexCLISourceVersion = "0.163.0"
	codexSourceRevision   = "83086188ae0614bd882818ff1aa23f3194962012"
	codexReleaseTagPrefix = "rust-v"
)

// buildVersion is set by the release build with -ldflags. It remains useful for
// local go run builds, where the source revision is not embedded.
var buildVersion = "dev"

type codexCLIVersionResponse struct {
	Current string `json:"current"`
	Latest  string `json:"latest,omitempty"`
	Update  bool   `json:"update"`
	Error   string `json:"error,omitempty"`
}

type appVersionResponse struct {
	Current  string                  `json:"current"`
	Latest   string                  `json:"latest,omitempty"`
	Update   bool                    `json:"update"`
	CodexCLI codexCLIVersionResponse `json:"codex_cli"`
	Error    string                  `json:"error,omitempty"`
}

func (p *proxyServer) handleAPIVersion(w http.ResponseWriter, r *http.Request) {
	response := appVersionResponse{
		Current:  buildVersion,
		CodexCLI: codexCLIVersionResponse{Current: codexCLISourceVersion},
	}
	if r.URL.Query().Get("check") == "1" {
		latest, err := fetchLatestVersion(r.Context())
		if err != nil {
			response.Error = err.Error()
		} else {
			response.Latest = latest
			response.Update = versionRevision(response.Current) != "" && versionRevision(response.Current) != versionRevision(latest)
		}
		codexLatest, err := fetchLatestCodexCLIRelease(r.Context())
		if err != nil {
			response.CodexCLI.Error = err.Error()
		} else {
			response.CodexCLI.Latest = codexLatest
			response.CodexCLI.Update = codexLatest != codexCLISourceVersion
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(response)
}

func fetchLatestVersion(requestContext context.Context) (string, error) {
	request, err := githubRequest(requestContext, "https://api.github.com/repos/"+versionRepository+"/commits/master")
	if err != nil {
		return "", err
	}
	response, err := (&http.Client{Timeout: 8 * time.Second}).Do(request)
	if err != nil {
		return "", fmt.Errorf("检查更新失败：%w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("检查更新失败：GitHub 返回 %s", response.Status)
	}
	var payload struct {
		SHA string `json:"sha"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return "", fmt.Errorf("读取更新信息失败：%w", err)
	}
	if payload.SHA == "" {
		return "", fmt.Errorf("检查更新失败：未返回版本号")
	}
	return shortRevision(payload.SHA), nil
}

func fetchLatestCodexCLIRelease(requestContext context.Context) (string, error) {
	request, err := githubRequest(requestContext, "https://api.github.com/repos/"+codexRepository+"/releases/latest")
	if err != nil {
		return "", err
	}
	response, err := (&http.Client{Timeout: 8 * time.Second}).Do(request)
	if err != nil {
		return "", fmt.Errorf("检查 Codex CLI 更新失败：%w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("检查 Codex CLI 更新失败：GitHub 返回 %s", response.Status)
	}
	var payload struct {
		TagName string `json:"tag_name"`
		Name    string `json:"name"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return "", fmt.Errorf("读取 Codex CLI 更新信息失败：%w", err)
	}
	version := strings.TrimPrefix(payload.TagName, codexReleaseTagPrefix)
	if version == "" || version == payload.TagName {
		version = strings.TrimSpace(payload.Name)
	}
	if version == "" {
		return "", fmt.Errorf("检查 Codex CLI 更新失败：未返回版本号")
	}
	return version, nil
}

func githubRequest(requestContext context.Context, endpoint string) (*http.Request, error) {
	request, err := http.NewRequestWithContext(requestContext, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "agent-go-proxy-version-check")
	return request, nil
}

func versionRevision(version string) string {
	version = strings.TrimSpace(version)
	if version == "" || version == "dev" {
		return ""
	}
	if index := strings.LastIndex(version, "-"); index >= 0 {
		version = version[index+1:]
	}
	return strings.TrimPrefix(version, "g")
}

func shortRevision(revision string) string {
	revision = strings.TrimSpace(revision)
	if len(revision) > 12 {
		return revision[:12]
	}
	return revision
}
