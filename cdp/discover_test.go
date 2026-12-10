package cdp

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestBrowserDirsPerOS(t *testing.T) {
	env := func(vars map[string]string) func(string) string {
		return func(k string) string { return vars[k] }
	}
	cases := []struct {
		goos, id string
		vars     map[string]string
		want     string
	}{
		{"darwin", Helium, nil, filepath.Join("/h", "Library", "Application Support", "net.imput.helium")},
		{"darwin", Arc, nil, filepath.Join("/h", "Library", "Application Support", "Arc", "User Data")},
		{"darwin", Yandex, nil, filepath.Join("/h", "Library", "Application Support", "Yandex", "YandexBrowser")},
		{"windows", Brave, map[string]string{"LOCALAPPDATA": "/lad"}, filepath.Join("/lad", "BraveSoftware", "Brave-Browser", "User Data")},
		{"windows", Edge, nil, filepath.Join("/h", "AppData", "Local", "Microsoft", "Edge", "User Data")},
		{"linux", Chromium, map[string]string{"XDG_CONFIG_HOME": "/xdg"}, filepath.Join("/xdg", "chromium")},
		{"linux", Helium, nil, filepath.Join("/h", ".config", "net.imput.helium")},
		{"linux", "", nil, filepath.Join("/h", ".config", "google-chrome")},
		{"linux", " Chrome ", nil, filepath.Join("/h", ".config", "google-chrome")},
	}
	for _, c := range cases {
		got, err := browserDir(c.goos, c.id, "", "/h", env(c.vars))
		if err != nil || got != c.want {
			t.Errorf("%s/%s = %q, %v; want %q", c.goos, c.id, got, err, c.want)
		}
	}
	for _, bad := range []struct{ goos, id string }{{"linux", "netscape"}, {"windows", Arc}, {"plan9", Brave}} {
		if _, err := browserDir(bad.goos, bad.id, "", "/h", env(nil)); err == nil {
			t.Errorf("%s/%s accepted", bad.goos, bad.id)
		}
	}
}

func TestDiscoverListsWhatIsInstalled(t *testing.T) {
	base := filepath.Join("/h", "Library", "Application Support")
	present := map[string]bool{
		filepath.Join(base, "Google", "Chrome"):                          true,
		filepath.Join(base, "Google", "Chrome Canary"):                   true,
		filepath.Join(base, "net.imput.helium"):                          true,
		filepath.Join(base, "net.imput.helium", "DevToolsActivePort"):    true,
		filepath.Join(base, "BraveSoftware", "Brave-Browser"):            true,
		filepath.Join(base, "BraveSoftware", "Brave-Browser", "Default"): true,
		filepath.Join(base, "Microsoft Edge Dev", "DevToolsActivePort"):  true,
	}
	got := discover("darwin", "/h", func(string) string { return "" }, func(p string) bool { return present[p] })
	want := []Installed{
		{ID: Chrome, Channel: Stable, Name: "Google Chrome", UserDataDir: filepath.Join(base, "Google", "Chrome")},
		{ID: Chrome, Channel: Canary, Name: "Google Chrome Canary", UserDataDir: filepath.Join(base, "Google", "Chrome Canary")},
		{ID: Helium, Name: "Helium", UserDataDir: filepath.Join(base, "net.imput.helium"), DebuggingOn: true},
		{ID: Brave, Name: "Brave", UserDataDir: filepath.Join(base, "BraveSoftware", "Brave-Browser")},
	}
	if len(got) != len(want) {
		t.Fatalf("found %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestBrowserNames(t *testing.T) {
	for _, c := range []struct {
		id      string
		channel Channel
		want    string
	}{{"", "", "Google Chrome"}, {Chrome, Beta, "Google Chrome Beta"}, {Helium, "", "Helium"}, {Yandex, Stable, "Яндекс Браузер"}, {"other", "", "other"}} {
		if got := BrowserName(c.id, c.channel); got != c.want {
			t.Errorf("BrowserName(%q, %q) = %q", c.id, c.channel, got)
		}
	}
}

// The chosen browser's DevToolsActivePort is read at every connection: a
// browser restarted on another port is found again.
func TestConnectRereadsTheChosenBrowsersPort(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv(EnvURL, "")
	dir, err := BrowserDataDir(Helium, "")
	if err != nil {
		t.Skip(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Connect(context.Background(), Options{Browser: Helium}); err == nil {
		t.Fatal("connected with no DevToolsActivePort")
	}
	for range 2 {
		f := newFakeChrome(t)
		content := f.port() + "\n" + f.path + "\n"
		if err := os.WriteFile(filepath.Join(dir, "DevToolsActivePort"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		b, err := Connect(context.Background(), Options{Browser: Helium})
		if err != nil {
			t.Fatal(err)
		}
		if b.Endpoint() != f.wsURL() {
			t.Errorf("connected to %s, want %s", b.Endpoint(), f.wsURL())
		}
		_ = b.Close()
	}
}
