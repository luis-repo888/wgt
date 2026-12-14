//go:build windows || darwin || guitest

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// fakeLoginItem 在内存里记录登录自启登记，可以注入错误。
type fakeLoginItem struct {
	enabled   bool
	enableErr error
	calls     int
}

func (f *fakeLoginItem) enable() error {
	f.calls++
	if f.enableErr != nil {
		return f.enableErr
	}
	f.enabled = true
	return nil
}

func (f *fakeLoginItem) disable() error {
	f.calls++
	f.enabled = false
	return nil
}

func (f *fakeLoginItem) isEnabled() (bool, error) {
	return f.enabled, nil
}

func newTestSettings(t *testing.T, item loginItem, languages ...string) *SettingsService {
	t.Helper()
	return &SettingsService{
		path:            filepath.Join(t.TempDir(), settingsDirName, settingsFileName),
		loginItem:       item,
		systemLanguages: languages,
	}
}

func TestInitDefaultsEnablesLaunchAtLoginOnce(t *testing.T) {
	item := &fakeLoginItem{}
	service := newTestSettings(t, item, "en-US")

	if err := service.initDefaults(); err != nil {
		t.Fatal(err)
	}
	if !item.enabled {
		t.Fatal("first run should enable launch at login")
	}

	// 用户关掉后再次启动，不能被重新打开。
	if _, err := service.Save(Settings{LaunchAtLogin: false, Language: LanguageSystem}); err != nil {
		t.Fatal(err)
	}
	if err := service.initDefaults(); err != nil {
		t.Fatal(err)
	}
	if item.enabled {
		t.Fatal("initDefaults re-enabled launch at login after the user turned it off")
	}

	info, err := os.Stat(service.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != settingsFileMode {
		t.Fatalf("settings file mode = %v", info.Mode().Perm())
	}
}

func TestInitDefaultsMarksInitializedWhenEnableFails(t *testing.T) {
	item := &fakeLoginItem{enableErr: errors.New("registry denied")}
	service := newTestSettings(t, item)

	if err := service.initDefaults(); err == nil {
		t.Fatal("expected the enable error to be reported")
	}

	stored, err := loadStoredSettings(service.path)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Initialized {
		t.Fatal("settings should be marked initialized so the next start does not retry")
	}
}

func TestSaveSettings(t *testing.T) {
	item := &fakeLoginItem{enabled: true}
	service := newTestSettings(t, item, "zh-Hans-CN")

	var notified []Language
	service.onLanguageChange = func(language Language) { notified = append(notified, language) }

	saved, err := service.Save(Settings{LaunchAtLogin: true, ConnectOnLogin: true, Language: LanguageEnglish})
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{LaunchAtLogin: true, ConnectOnLogin: true, Language: LanguageEnglish, ResolvedLanguage: LanguageEnglish}
	if saved != want {
		t.Fatalf("saved = %+v, want %+v", saved, want)
	}
	if item.calls != 0 {
		t.Fatal("unchanged launch-at-login should not touch the login item")
	}
	if len(notified) != 1 || notified[0] != LanguageEnglish {
		t.Fatalf("language notifications = %v", notified)
	}

	if !service.shouldConnectOnLogin() || service.resolvedLanguage() != LanguageEnglish {
		t.Fatal("saved settings not visible to the tray")
	}

	// 只改开关不改语言时，不再通知托盘。
	if _, err := service.Save(Settings{LaunchAtLogin: false, ConnectOnLogin: true, Language: LanguageEnglish}); err != nil {
		t.Fatal(err)
	}
	if item.enabled || len(notified) != 1 {
		t.Fatalf("enabled = %v, notifications = %v", item.enabled, notified)
	}
}

func TestSaveSettingsRejectsUnknownLanguage(t *testing.T) {
	service := newTestSettings(t, &fakeLoginItem{})

	if _, err := service.Save(Settings{Language: "fr"}); err == nil {
		t.Fatal("expected an error for an unknown language")
	}
}

func TestSaveSettingsWithoutLoginItem(t *testing.T) {
	service := newTestSettings(t, nil)

	if _, err := service.Save(Settings{Language: LanguageChinese}); err != nil {
		t.Fatalf("changing only the language should work without a login item: %v", err)
	}
	if _, err := service.Save(Settings{LaunchAtLogin: true, Language: LanguageChinese}); !errors.Is(err, errLoginItemUnavailable) {
		t.Fatalf("err = %v, want errLoginItemUnavailable", err)
	}
}

func TestLoadStoredSettingsRejectsCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), settingsFileName)
	if err := os.WriteFile(path, []byte("{"), settingsFileMode); err != nil {
		t.Fatal(err)
	}

	if _, err := loadStoredSettings(path); err == nil {
		t.Fatal("expected a parse error")
	}
}

func TestResolveLanguage(t *testing.T) {
	cases := []struct {
		name      string
		choice    Language
		languages []string
		want      Language
	}{
		{"explicit english", LanguageEnglish, []string{"zh-CN"}, LanguageEnglish},
		{"explicit chinese", LanguageChinese, []string{"en-US"}, LanguageChinese},
		{"system chinese", LanguageSystem, []string{"zh-Hans-CN", "en"}, LanguageChinese},
		{"system traditional chinese", LanguageSystem, []string{"zh-TW"}, LanguageChinese},
		{"system english first", LanguageSystem, []string{"en-US", "zh-CN"}, LanguageEnglish},
		{"system other language", LanguageSystem, []string{"ja-JP"}, LanguageEnglish},
		{"system unknown", LanguageSystem, nil, LanguageChinese},
		{"empty choice follows system", "", []string{"en"}, LanguageEnglish},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveLanguage(tc.choice, tc.languages); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLaunchedAtLogin(t *testing.T) {
	if !launchedAtLogin([]string{launchedAtLoginArg}) {
		t.Fatal("expected launch at login")
	}
	if launchedAtLogin(nil) || launchedAtLogin([]string{"-other"}) {
		t.Fatal("manual launch detected as login launch")
	}
}

func TestTrayTexts(t *testing.T) {
	for language, texts := range trayTexts {
		if texts.openWindow == "" || texts.quit == "" || texts.stateLabel("connected") == "" {
			t.Fatalf("incomplete tray texts for %q", language)
		}
	}
	if textsFor("fr") != trayTexts[LanguageChinese] {
		t.Fatal("unknown language should fall back to Chinese")
	}
}
