package mixin

import (
	"runtime"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUserAgentFromBuildInfo(t *testing.T) {
	const mod = "github.com/fox-one/mixin-sdk-go/v3"

	tests := []struct {
		name   string
		info   *debug.BuildInfo
		goos   string
		goarch string
		want   string
	}{
		{
			name: "cmd package with release versions",
			info: &debug.BuildInfo{
				Path: "github.com/example/project/cmd/app-server",
				Main: debug.Module{
					Path:    "github.com/example/project",
					Version: "v1.0.0",
				},
				Deps: []*debug.Module{
					{Path: mod, Version: "v3.2.0"},
				},
			},
			goos:   "linux",
			goarch: "amd64",
			want:   "app-server/1.0.0 (Linux; amd64) mixin-sdk-go/3.2.0",
		},
		{
			name: "cmd package with devel main version",
			info: &debug.BuildInfo{
				Path: "github.com/example/project/cmd/app-server",
				Main: debug.Module{
					Path:    "github.com/example/project",
					Version: "(devel)",
				},
				Deps: []*debug.Module{
					{Path: mod, Version: "v3.2.0"},
				},
			},
			goos:   "darwin",
			goarch: "arm64",
			want:   "app-server (Darwin; arm64) mixin-sdk-go/3.2.0",
		},
		{
			name: "root package with major version suffix",
			info: &debug.BuildInfo{
				Path: "github.com/example/app-server/v2",
				Main: debug.Module{
					Path:    "github.com/example/app-server/v2",
					Version: "v2.5.1",
				},
				Deps: []*debug.Module{
					{Path: mod, Version: "v3.4.0"},
				},
			},
			goos:   "windows",
			goarch: "amd64",
			want:   "app-server/2.5.1 (Windows; amd64) mixin-sdk-go/3.4.0",
		},
		{
			name: "root package with v10 major version suffix",
			info: &debug.BuildInfo{
				Path: "github.com/example/app-server/v10",
				Main: debug.Module{
					Path:    "github.com/example/app-server/v10",
					Version: "v10.0.0-rc.1",
				},
				Deps: []*debug.Module{
					{Path: mod, Version: "v3.4.0"},
				},
			},
			goos:   "linux",
			goarch: "arm64",
			want:   "app-server/10.0.0-rc.1 (Linux; arm64) mixin-sdk-go/3.4.0",
		},
		{
			name: "command-line-arguments falls back to main module path",
			info: &debug.BuildInfo{
				Path: "command-line-arguments",
				Main: debug.Module{
					Path:    "github.com/example/my-bot/v3",
					Version: "(devel)",
				},
				Deps: []*debug.Module{
					{Path: mod, Version: "v3.2.0"},
				},
			},
			goos:   "linux",
			goarch: "amd64",
			want:   "my-bot (Linux; amd64) mixin-sdk-go/3.2.0",
		},
		{
			name: "local replace omits sdk version",
			info: &debug.BuildInfo{
				Path: "github.com/example/project/cmd/app-server",
				Main: debug.Module{
					Path:    "github.com/example/project",
					Version: "v1.0.0",
				},
				Deps: []*debug.Module{
					{
						Path:    mod,
						Version: "v3.2.0",
						Replace: &debug.Module{
							Path:    "../mixin-sdk-go",
							Version: "",
						},
					},
				},
			},
			goos:   "linux",
			goarch: "amd64",
			want:   "app-server/1.0.0 (Linux; amd64) mixin-sdk-go",
		},
		{
			name: "fork replace uses replace version",
			info: &debug.BuildInfo{
				Path: "github.com/example/project/cmd/app-server",
				Main: debug.Module{
					Path:    "github.com/example/project",
					Version: "v1.0.0",
				},
				Deps: []*debug.Module{
					{
						Path:    mod,
						Version: "v3.2.0",
						Replace: &debug.Module{
							Path:    "github.com/fork/mixin-sdk-go/v3",
							Version: "v3.2.1-custom",
						},
					},
				},
			},
			goos:   "freebsd",
			goarch: "amd64",
			want:   "app-server/1.0.0 (FreeBSD; amd64) mixin-sdk-go/3.2.1-custom",
		},
		{
			name: "sdk repo root deduplicates app segment with version",
			info: &debug.BuildInfo{
				Path: mod,
				Main: debug.Module{
					Path:    mod,
					Version: "v3.4.0",
				},
			},
			goos:   "linux",
			goarch: "amd64",
			want:   "mixin-sdk-go/3.4.0 (Linux; amd64)",
		},
		{
			name: "sdk repo root deduplicates app segment in devel",
			info: &debug.BuildInfo{
				Path: mod,
				Main: debug.Module{
					Path:    mod,
					Version: "(devel)",
				},
			},
			goos:   "linux",
			goarch: "amd64",
			want:   "mixin-sdk-go (Linux; amd64)",
		},
		{
			name: "sdk repo go test strips .test and deduplicates",
			info: &debug.BuildInfo{
				Path: mod + ".test",
				Main: debug.Module{
					Path:    mod,
					Version: "(devel)",
				},
			},
			goos:   "linux",
			goarch: "amd64",
			want:   "mixin-sdk-go (Linux; amd64)",
		},
		{
			name: "downstream go test with v2 suffix strips .test and v2",
			info: &debug.BuildInfo{
				Path: "github.com/example/app-server/v2.test",
				Main: debug.Module{
					Path:    "github.com/example/app-server/v2",
					Version: "(devel)",
				},
				Deps: []*debug.Module{
					{Path: mod, Version: "v3.4.0"},
				},
			},
			goos:   "linux",
			goarch: "amd64",
			want:   "app-server (Linux; amd64) mixin-sdk-go/3.4.0",
		},
		{
			name: "sdk repo cmd subpackage keeps cmd name",
			info: &debug.BuildInfo{
				Path: mod + "/cmd/mixin-cli",
				Main: debug.Module{
					Path:    mod,
					Version: "v3.4.0",
				},
			},
			goos:   "darwin",
			goarch: "arm64",
			want:   "mixin-cli/3.4.0 (Darwin; arm64) mixin-sdk-go/3.4.0",
		},
		{
			name:   "nil build info omits app and sdk version",
			info:   nil,
			goos:   "linux",
			goarch: "amd64",
			want:   "mixin-sdk-go (Linux; amd64)",
		},
		{
			name: "empty paths omit app segment",
			info: &debug.BuildInfo{
				Path: "command-line-arguments",
				Main: debug.Module{},
				Deps: []*debug.Module{
					{Path: mod, Version: "v3.2.0"},
				},
			},
			goos:   "linux",
			goarch: "amd64",
			want:   "mixin-sdk-go/3.2.0 (Linux; amd64)",
		},
		{
			name: "pseudo version strips leading v",
			info: &debug.BuildInfo{
				Path: "github.com/example/worker",
				Main: debug.Module{
					Path:    "github.com/example/worker",
					Version: "v0.0.0-20260101120000-abcdef123456",
				},
				Deps: []*debug.Module{
					{Path: mod, Version: "v3.4.0-0.20260101120000-123456abcdef"},
				},
			},
			goos:   "linux",
			goarch: "amd64",
			want:   "worker/0.0.0-20260101120000-abcdef123456 (Linux; amd64) mixin-sdk-go/3.4.0-0.20260101120000-123456abcdef",
		},
		{
			name: "non-major v1 segment is preserved as app name",
			info: &debug.BuildInfo{
				Path: "github.com/example/v1",
				Main: debug.Module{
					Path:    "github.com/example/v1",
					Version: "v1.2.3",
				},
				Deps: []*debug.Module{
					{Path: mod, Version: "v3.2.0"},
				},
			},
			goos:   "linux",
			goarch: "amd64",
			want:   "v1/1.2.3 (Linux; amd64) mixin-sdk-go/3.2.0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := userAgentFromBuildInfo(tc.info, mod, tc.goos, tc.goarch)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestDefaultUserAgentAndUseUserAgent(t *testing.T) {
	oldAgent := httpClient.Header.Get("User-Agent")
	t.Cleanup(func() {
		UseUserAgent(oldAgent)
	})

	wantDefault := "mixin-sdk-go " + formatPlatform(runtime.GOOS, runtime.GOARCH)
	require.Equal(t, wantDefault, defaultUserAgent())

	UseUserAgent("CustomApp/1.0")
	require.Equal(t, "CustomApp/1.0", httpClient.Header.Get("User-Agent"))

	UseUserAgent("")
	require.Equal(t, wantDefault, httpClient.Header.Get("User-Agent"))
}
