package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// EnvURL names the environment variable that overrides discovery with an
// explicit address, the same as Options.URL.
const EnvURL = "SOCIAL_CONTACTS_CDP_URL"

// Channel is a Chrome release channel. Each keeps its own user data directory,
// and so its own DevToolsActivePort.
type Channel string

const (
	Stable Channel = "stable"
	Beta   Channel = "beta"
	Dev    Channel = "dev"
	Canary Channel = "canary"
)

// Chromium browsers this package finds by their default profile directory.
// Chrome comes in channels; the others have one profile directory each.
const (
	Chrome   = "chrome"
	Helium   = "helium"
	Brave    = "brave"
	Arc      = "arc"
	Edge     = "edge"
	Yandex   = "yandex"
	Chromium = "chromium"
)

// browserDirs is each browser's default user data directory per OS, relative
// to the OS's base (macOS: ~/Library/Application Support, Windows:
// %LOCALAPPDATA%, Linux: $XDG_CONFIG_HOME or ~/.config). Empty: the browser
// has no build there whose directory is known; a profile directory or an
// address can still be given by hand.
var browserDirs = []struct {
	id, name               string
	darwin, windows, linux string
}{
	{Helium, "Helium", "net.imput.helium", "", "net.imput.helium"},
	{Brave, "Brave", "BraveSoftware/Brave-Browser", "BraveSoftware/Brave-Browser/User Data", "BraveSoftware/Brave-Browser"},
	{Arc, "Arc", "Arc/User Data", "", ""},
	{Edge, "Microsoft Edge", "Microsoft Edge", "Microsoft/Edge/User Data", "microsoft-edge"},
	{Yandex, "Яндекс Браузер", "Yandex/YandexBrowser", "Yandex/YandexBrowser/User Data", "yandex-browser"},
	{Chromium, "Chromium", "Chromium", "Chromium/User Data", "chromium"},
}

var channels = []Channel{Stable, Beta, Dev, Canary}

// Installed is a Chromium browser found on this machine: its profile
// directory exists.
type Installed struct {
	// ID is one of the browser constants; Channel is set for Chrome only.
	ID      string  `json:"id"`
	Channel Channel `json:"channel,omitempty"`
	Name    string  `json:"name"`
	// UserDataDir is where the browser writes DevToolsActivePort.
	UserDataDir string `json:"user_data_dir"`
	// DebuggingOn: DevToolsActivePort is there, so remote debugging was
	// switched on (the browser may have quit since).
	DebuggingOn bool `json:"debugging_on"`
}

// Discover lists the Chromium browsers installed on this machine: Chrome by
// channel, then the others, each whose profile directory exists.
func Discover() []Installed {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return discover(runtime.GOOS, home, os.Getenv, exists)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func discover(goos, home string, getenv func(string) string, exists func(string) bool) []Installed {
	var out []Installed
	add := func(id string, channel Channel) {
		dir, err := browserDir(goos, id, channel, home, getenv)
		if err != nil || !exists(dir) {
			return
		}
		out = append(out, Installed{
			ID: id, Channel: channel, Name: BrowserName(id, channel), UserDataDir: dir,
			DebuggingOn: exists(filepath.Join(dir, "DevToolsActivePort")),
		})
	}
	for _, channel := range channels {
		add(Chrome, channel)
	}
	for _, b := range browserDirs {
		add(b.id, "")
	}
	return out
}

// BrowserName is how a browser is called to the user.
func BrowserName(id string, channel Channel) string {
	if id == "" || id == Chrome {
		switch channel {
		case Beta:
			return "Google Chrome Beta"
		case Dev:
			return "Google Chrome Dev"
		case Canary:
			return "Google Chrome Canary"
		}
		return "Google Chrome"
	}
	for _, b := range browserDirs {
		if b.id == id {
			return b.name
		}
	}
	return id
}

// BrowserDataDir is where a browser keeps its profiles on this machine — the
// directory it writes DevToolsActivePort into. The channel matters for Chrome
// only.
func BrowserDataDir(id string, channel Channel) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return browserDir(runtime.GOOS, id, channel, home, os.Getenv)
}

// UserDataDir is where Chrome of the given channel keeps its profiles on this
// machine — the directory Chrome writes DevToolsActivePort into.
func UserDataDir(channel Channel) (string, error) {
	return BrowserDataDir(Chrome, channel)
}

func browserDir(goos, id string, channel Channel, home string, getenv func(string) string) (string, error) {
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "" || id == Chrome {
		return userDataDir(goos, channel, home, getenv)
	}
	base, err := osBase(goos, home, getenv)
	if err != nil {
		return "", err
	}
	for _, b := range browserDirs {
		if b.id != id {
			continue
		}
		rel := map[string]string{"darwin": b.darwin, "windows": b.windows, "linux": b.linux}[goos]
		if rel == "" {
			return "", fmt.Errorf("где %s на %s хранит профиль, неизвестно: укажите каталог профиля "+
				"или адрес отладки вручную (%s)", b.name, goos, EnvURL)
		}
		return filepath.Join(base, filepath.FromSlash(rel)), nil
	}
	return "", fmt.Errorf("неизвестный браузер %q: %s", id, strings.Join(BrowserIDs(), ", "))
}

// BrowserIDs are the browsers Discover and Options.Browser know.
func BrowserIDs() []string {
	ids := []string{Chrome}
	for _, b := range browserDirs {
		ids = append(ids, b.id)
	}
	return ids
}

func osBase(goos, home string, getenv func(string) string) (string, error) {
	switch goos {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support"), nil
	case "windows":
		if base := getenv("LOCALAPPDATA"); base != "" {
			return base, nil
		}
		return filepath.Join(home, "AppData", "Local"), nil
	case "linux":
		if base := getenv("XDG_CONFIG_HOME"); base != "" {
			return base, nil
		}
		return filepath.Join(home, ".config"), nil
	}
	return "", fmt.Errorf("браузеры на %s не ищутся: укажите адрес отладки вручную (%s)", goos, EnvURL)
}

// userDataDir follows Chromium's chrome_paths_{mac,win,linux}: the default
// user data directory per OS and channel.
func userDataDir(goos string, channel Channel, home string, getenv func(string) string) (string, error) {
	if channel == "" {
		channel = Stable
	}
	base, err := osBase(goos, home, getenv)
	if err != nil {
		return "", err
	}
	var names map[Channel]string
	switch goos {
	case "darwin":
		base = filepath.Join(base, "Google")
		names = map[Channel]string{Stable: "Chrome", Beta: "Chrome Beta", Dev: "Chrome Dev", Canary: "Chrome Canary"}
	case "windows":
		base = filepath.Join(base, "Google")
		names = map[Channel]string{
			Stable: filepath.Join("Chrome", "User Data"),
			Beta:   filepath.Join("Chrome Beta", "User Data"),
			Dev:    filepath.Join("Chrome Dev", "User Data"),
			Canary: filepath.Join("Chrome SxS", "User Data"),
		}
	case "linux":
		names = map[Channel]string{
			Stable: "google-chrome", Beta: "google-chrome-beta",
			Dev: "google-chrome-unstable", Canary: "google-chrome-canary",
		}
	}
	name, ok := names[channel]
	if !ok {
		return "", fmt.Errorf("неизвестный канал Chrome %q", channel)
	}
	return filepath.Join(base, name), nil
}

// ReadActivePort reads DevToolsActivePort from a user data directory and
// returns the browser's websocket address.
//
// Chrome writes the file when remote debugging is on: the port on the first
// line, the browser target's websocket path on the second. The path carries a
// per-launch id, so the address cannot be guessed — and with auto-connect
// Chrome serves no /json/version to look it up.
func ReadActivePort(userDataDir string) (string, error) {
	path := filepath.Join(userDataDir, "DevToolsActivePort")
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("%w (нет файла %s)", ErrNotEnabled, path)
	case errors.Is(err, fs.ErrPermission):
		return "", fmt.Errorf("%w (%s: %v)", ErrProfileUnreadable, path, err)
	case err != nil:
		return "", fmt.Errorf("не прочитать %s: %w", path, err)
	}

	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) < 2 {
		return "", fmt.Errorf("%w (в %s нет порта и пути)", ErrNotEnabled, path)
	}
	port, err := strconv.Atoi(lines[0])
	if err != nil || port <= 0 || port > 65535 {
		return "", fmt.Errorf("в %s неверный порт %q", path, lines[0])
	}
	if !strings.HasPrefix(lines[1], "/") {
		return "", fmt.Errorf("в %s неверный путь %q", path, lines[1])
	}
	return "ws://127.0.0.1:" + strconv.Itoa(port) + lines[1], nil
}

// endpoint decides where to connect: an explicit address first, then
// DevToolsActivePort of the chosen profile directory, read anew at every
// connection, since the browser picks a new port at each launch.
func endpoint(ctx context.Context, opts Options) (string, error) {
	explicit := strings.TrimSpace(opts.URL)
	if explicit == "" {
		explicit = strings.TrimSpace(os.Getenv(EnvURL))
	}
	if explicit != "" {
		return resolveURL(ctx, explicit)
	}
	dir := strings.TrimSpace(opts.UserDataDir)
	if dir == "" {
		var err error
		if dir, err = BrowserDataDir(opts.Browser, opts.Channel); err != nil {
			return "", err
		}
	}
	return ReadActivePort(dir)
}

// resolveURL accepts a browser websocket address as is, or the HTTP address of
// a Chrome started with --remote-debugging-port, whose /json/version names the
// websocket.
func resolveURL(ctx context.Context, raw string) (string, error) {
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("неверный адрес отладки %q: %w", raw, err)
	}
	switch u.Scheme {
	case "ws", "wss":
		return raw, nil
	case "http", "https":
	default:
		return "", fmt.Errorf("неверный адрес отладки %q: нужен ws:// или http://", raw)
	}

	u.Path = strings.TrimSuffix(u.Path, "/") + "/json/version"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		if isRefused(err) {
			return "", fmt.Errorf("%w (по адресу %s никто не слушает)", ErrNotEnabled, raw)
		}
		return "", fmt.Errorf("не связаться с Chrome по %s: %w", raw, err)
	}
	defer resp.Body.Close()
	var version struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s ответил %s: укажите адрес ws:// из DevToolsActivePort", u, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&version); err != nil || version.WebSocketDebuggerURL == "" {
		return "", fmt.Errorf("%s не назвал адрес websocket", u)
	}
	return version.WebSocketDebuggerURL, nil
}

// httpClient never goes through a proxy: the debugging port is local, and a
// proxy from the environment would only get in the way.
var httpClient = &http.Client{Transport: &http.Transport{Proxy: nil}}
