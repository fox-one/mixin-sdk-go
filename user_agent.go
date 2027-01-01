package mixin

import (
	"reflect"
	"runtime"
	"runtime/debug"
	"strings"
)

const sdkName = "mixin-sdk-go"

var sdkModulePath = reflect.TypeFor[Client]().PkgPath()

func defaultUserAgent() string {
	info, _ := debug.ReadBuildInfo()
	return userAgentFromBuildInfo(info, sdkModulePath, runtime.GOOS, runtime.GOARCH)
}

// UseUserAgent sets the User-Agent for REST requests and Blaze handshakes.
// Call it before starting requests. An empty value restores the SDK default.
func UseUserAgent(value string) {
	if value == "" {
		value = defaultUserAgent()
	}
	httpClient.SetHeader("User-Agent", value)
}

func userAgentFromBuildInfo(info *debug.BuildInfo, sdkMod, goos, goarch string) string {
	sdkProduct := formatProduct(sdkName, buildInfoSDKVersion(info, sdkMod))
	platform := formatPlatform(goos, goarch)

	appName, appVersion := buildInfoApp(info, sdkMod)
	if appName == "" {
		return sdkProduct + " " + platform
	}
	return formatProduct(appName, appVersion) + " " + platform + " " + sdkProduct
}

func buildInfoApp(info *debug.BuildInfo, sdkMod string) (name, version string) {
	if info == nil {
		return "", ""
	}
	isSelfModule := sdkMod != "" && info.Main.Path == sdkMod

	if p := strings.TrimSuffix(strings.TrimSpace(info.Path), ".test"); p != "" && p != "command-line-arguments" {
		if !(isSelfModule && p == sdkMod) {
			name = extractPathName(p)
		}
	}
	if name == "" && !isSelfModule {
		name = extractPathName(info.Main.Path)
	}
	if name == "" {
		return "", ""
	}
	return name, normalizeVersion(info.Main.Version)
}

func buildInfoSDKVersion(info *debug.BuildInfo, sdkMod string) string {
	if info == nil || sdkMod == "" {
		return ""
	}
	if info.Main.Path == sdkMod {
		return normalizeVersion(info.Main.Version)
	}
	for _, dep := range info.Deps {
		if dep == nil || dep.Path != sdkMod {
			continue
		}
		if dep.Replace != nil {
			return normalizeVersion(dep.Replace.Version)
		}
		return normalizeVersion(dep.Version)
	}
	return ""
}

func extractPathName(importPath string) string {
	importPath = strings.Trim(strings.TrimSpace(importPath), "/")
	if importPath == "" || importPath == "command-line-arguments" {
		return ""
	}
	parts := strings.Split(importPath, "/")
	last := parts[len(parts)-1]
	if isMajorVersionSegment(last) {
		if len(parts) < 2 {
			return ""
		}
		last = parts[len(parts)-2]
	}
	if last == "" || last == "." || last == ".." || last == "command-line-arguments" {
		return ""
	}
	return last
}

func isMajorVersionSegment(s string) bool {
	if len(s) < 2 || s[0] != 'v' {
		return false
	}
	if len(s) == 2 {
		return s[1] >= '2' && s[1] <= '9'
	}
	if s[1] < '1' || s[1] > '9' {
		return false
	}
	for i := 2; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func normalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || v == "(devel)" {
		return ""
	}
	if len(v) >= 2 && v[0] == 'v' && v[1] >= '0' && v[1] <= '9' {
		v = v[1:]
	}
	return v
}

func formatProduct(name, version string) string {
	if version == "" {
		return name
	}
	return name + "/" + version
}

func formatPlatform(goos, goarch string) string {
	osName := formatOSName(goos)
	if goarch == "" {
		return "(" + osName + ")"
	}
	return "(" + osName + "; " + goarch + ")"
}

func formatOSName(goos string) string {
	switch goos {
	case "linux":
		return "Linux"
	case "darwin":
		return "Darwin"
	case "windows":
		return "Windows"
	case "freebsd":
		return "FreeBSD"
	case "openbsd":
		return "OpenBSD"
	case "netbsd":
		return "NetBSD"
	case "dragonfly":
		return "DragonFly"
	case "ios":
		return "iOS"
	case "android":
		return "Android"
	case "js":
		return "JS"
	case "aix":
		return "AIX"
	case "solaris":
		return "Solaris"
	case "illumos":
		return "illumos"
	case "plan9":
		return "Plan9"
	case "wasip1":
		return "WASI"
	}
	if goos == "" {
		return "Unknown"
	}
	if goos[0] >= 'a' && goos[0] <= 'z' {
		return string(goos[0]-('a'-'A')) + goos[1:]
	}
	return goos
}
