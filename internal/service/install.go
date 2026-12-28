package service

import (
	"agenterm/internal/components"
	"agenterm/internal/i18n"
	"agenterm/internal/installer"
	"agenterm/internal/protocol"
	"agenterm/internal/version"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

var validDownloadTag = regexp.MustCompile(`^v[0-9A-Za-z._+-]+$`)
var validInstallCredential = regexp.MustCompile(`^(?:[A-Za-z0-9]{6}|[A-Za-z0-9_-]{14})$`)
var safeShellURL = regexp.MustCompile(`^[A-Za-z0-9._~:/%-]+$`)

const shortCodeLength = 6
const clientDownloadPath = "/downloads/client/"

// connectionPageURL derives the public page address from the device credential.
func connectionPageURL(token, code string) (*url.URL, error) {
	device, err := protocol.Decode(token)
	if err != nil {
		return nil, err
	}
	secret := device.Secret
	if code != "" {
		if len(code) != shortCodeLength || !validInstallCredential.MatchString(code) {
			return nil, fmt.Errorf("invalid short code")
		}
		secret = code
	}
	u, err := url.Parse(device.URL)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "wss" {
		u.Scheme = "https"
	} else {
		u.Scheme = "http"
	}
	u.Path = strings.TrimSuffix(u.Path, "/client") + "/c/" + secret
	u.RawPath = ""
	return u, nil
}

func installAddress(u *url.URL) string {
	if u.Scheme == "https" {
		return u.String()
	}
	return u.Host + u.EscapedPath()
}

type installationCommands struct {
	PowerShell, CMD, Shell string
}

func installCommands(token, code string) installationCommands {
	u, err := connectionPageURL(token, code)
	if err != nil {
		return installationCommands{}
	}
	return installCommandsForURL(u)
}

func installCommandsForURL(u *url.URL) installationCommands {
	address := installAddress(u)
	shellURL := address + ".sh"
	if !safeShellURL.MatchString(shellURL) {
		shellURL = shQuote(shellURL)
	}
	shell := fmt.Sprintf("curl -fL %s|sh", shellURL)
	// Invoke-RestMethod needs an explicit scheme, including for local HTTP servers.
	psURL := u.String() + ".ps1"
	if !safeShellURL.MatchString(psURL) {
		psURL = psQuote(psURL)
	}
	cmd := "curl -qfgsS " + address + ".win|cmd /d /q"
	return installationCommands{PowerShell: "irm " + psURL + "|iex", CMD: cmd, Shell: shell}
}

// A pipe is parsed as interactive input, so batch labels cannot run there.
// Keep the entire operation in one FOR block. Only run the fully downloaded
// batch file and reconnect its stdin to the original console for consent.
func cmdBootstrap(address string) string {
	return `for %i in ("%TEMP%\agenterm.%RANDOM%-%RANDOM%") do (md "%~i" && (curl.exe -q -gfsS --url "` + address + `.cmd" -o "%~i\run.cmd" && "%~i\run.cmd" <CON & rd /s /q "%~i"))` + "\r\n"
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func installerExtension(userAgent string) string {
	userAgent = strings.ToLower(strings.TrimSpace(userAgent))
	if strings.HasPrefix(userAgent, "curl/") {
		return ".sh"
	}
	for product := range strings.FieldsSeq(userAgent) {
		if strings.HasPrefix(product, "powershell/") || strings.HasPrefix(product, "windowspowershell/") {
			return ".ps1"
		}
	}
	return ""
}

// Device credentials and short-code aliases share the invitation routes.
func (s *frontend) installWrapper(tag string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
			writeControlError(w, methodNotAllowed("GET, HEAD, POST"))
			return
		}
		if !validDownloadTag.MatchString(tag) || !strings.HasPrefix(r.URL.Path, "/c/") {
			writeNotFound(w)
			return
		}
		credential := strings.TrimPrefix(r.URL.Path, "/c/")
		extension := path.Ext(credential)
		credential = strings.TrimSuffix(credential, extension)
		redeem := r.Method == http.MethodPost
		if !validInstallCredential.MatchString(credential) ||
			(extension != "" && (redeem || (extension != ".sh" && extension != ".ps1" && extension != ".cmd" && extension != ".win"))) {
			writeNotFound(w)
			return
		}
		if (redeem || (r.Method == http.MethodHead && r.Header.Get(version.Header) != "")) && !acceptClientVersion(w, r) {
			return
		}
		entry, err := controlCall[installerInvitation](r.Context(), s.control, "invitation", invitationRequest{
			Identity: requestIdentity{Header: r.Header, RemoteAddr: r.RemoteAddr}, Secret: credential,
			Consume: redeem,
		})
		if err != nil {
			writeControlError(w, err)
			return
		}
		code := ""
		if len(credential) == shortCodeLength {
			code = credential
		} else if !entry.DeviceToken {
			writeControlError(w, localizedError(protocol.InvalidInvitation, "invalid.invitation"))
			return
		}
		source, decodeErr := protocol.Decode(entry.Token)
		if decodeErr != nil {
			writeStatusError(w, http.StatusInternalServerError, i18n.Text(i18n.Terminal(), "invalid.invitation"))
			return
		}
		if source.TemporaryOnly {
			w.Header().Set(protocol.ConnectionModeHeader, protocol.TemporaryConnectionMode)
		}
		if redeem {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"token": entry.Token})
			return
		}
		if extension == "" {
			w.Header().Add("Vary", "User-Agent")
			extension = installerExtension(r.UserAgent())
		}
		if extension == "" {
			serveInvitationPage(w, r, entry, code)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if extension == ".win" {
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(cmdBootstrap(browserInvitationURL(entry.Token, code))))
			}
			return
		}
		value := entry.Token
		clientURL := source.URL
		u, parseErr := url.Parse(clientURL)
		if parseErr != nil || u.Host == "" || (u.Scheme != "ws" && u.Scheme != "wss") {
			writeControlError(w, localizedError(protocol.InstallerUnavailable, "installer.unavailable"))
			return
		}
		if u.Scheme == "wss" {
			u.Scheme = "https"
		} else {
			u.Scheme = "http"
		}
		u.Path = strings.TrimSuffix(u.Path, "/client") + "/downloads/" + tag
		base := u.String()
		script, err := installer.Script("install" + extension)
		if err != nil {
			writeControlError(w, localizedError(protocol.InstallerUnavailable, "installer.unavailable"))
			return
		}
		body := strings.ReplaceAll(string(script), "@RELEASE_TAG@", tag)
		switch extension {
		case ".ps1":
			body = "& {\n" + body + "\n} " + psQuote(value) + " " + psQuote(base) + "\n"
		case ".cmd":
			body = strings.NewReplacer("%~1", value, "%~2", strings.ReplaceAll(base, "%", "%%")).Replace(body)
		default:
			body = "#!/bin/sh\n{\nset -- " + shQuote(value) + " " + shQuote(base) + "\n" + strings.TrimPrefix(body, "#!/bin/sh\n") + "\n}\n"
		}
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(body))
		}
	})
}

// Serve the bundled client through versioned assets and stable platform links.
func downloadHandler(tag string, assets fs.FS) http.Handler {
	versionedAssets := components.Downloads(assets, "agenterm-client-cli")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeControlError(w, methodNotAllowed("GET, HEAD"))
			return
		}
		if !validDownloadTag.MatchString(tag) {
			writeNotFound(w)
			return
		}
		if target, ok := strings.CutPrefix(r.URL.Path, clientDownloadPath); ok {
			name := clientDownloadName(target)
			if name == "" {
				writeNotFound(w)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.ServeFileFS(w, r, assets, name)
			return
		}
		name, ok := strings.CutPrefix(r.URL.Path, "/downloads/"+tag+"/")
		if !ok {
			writeNotFound(w)
			return
		}
		if name == "install.sh" || name == "install.cmd" || name == "install.ps1" {
			script, err := installer.Script(name)
			if err != nil {
				writeNotFound(w)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			body := strings.ReplaceAll(string(script), "@RELEASE_TAG@", tag)
			if name == "install.ps1" {
				// Windows PowerShell 5.1 uses the system code page for BOM-less files.
				body = "\ufeff" + body
			}
			http.ServeContent(w, r, name, time.Time{}, strings.NewReader(body))
			return
		}
		if name != "SHA256SUMS" && !clientAsset.MatchString(strings.TrimSuffix(name, ".sha256")) {
			writeNotFound(w)
			return
		}
		http.ServeFileFS(w, r, versionedAssets, name)
	})
}

func clientDownloadName(target string) string {
	platform, arch, _ := strings.Cut(target, "/")
	if arch != "amd64" && arch != "arm64" {
		return ""
	}
	name := "agenterm-client-cli-" + platform + "-" + arch
	switch platform {
	case "macos", "linux":
		return name
	case "windows":
		return name + ".exe"
	default:
		return ""
	}
}

var clientAsset = regexp.MustCompile(`^agenterm-client-cli-((macos|linux)-(amd64|arm64)(\.tar\.gz)?|windows-(amd64|arm64)(\.exe|\.tar\.gz))$`)
