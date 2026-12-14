//go:build windows || darwin || guitest

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// settingsDirName / settingsFileName 组成每个用户自己的界面设置路径：<用户配置目录>/wgt/gui.json。
	settingsDirName  = "wgt"
	settingsFileName = "gui.json"
	settingsFileMode = 0o600
	settingsDirMode  = 0o700
)

var (
	errSettingsUnavailable  = errors.New("settings file location unavailable")
	errLoginItemUnavailable = errors.New("launch at login is unavailable")
)

// Language 是用户在设置里选的语言；LanguageSystem 表示跟随系统。
type Language string

// 设置里可选的语言。
const (
	LanguageSystem  Language = "system"
	LanguageChinese Language = "zh"
	LanguageEnglish Language = "en"
)

// Settings 是前端看到的完整设置；LaunchAtLogin 以系统里的实际登记为准，不存进文件。
type Settings struct {
	LaunchAtLogin  bool     `json:"launch_at_login"`
	ConnectOnLogin bool     `json:"connect_on_login"`
	Language       Language `json:"language"`

	// ResolvedLanguage 是最终使用的界面语言（zh / en），只读。
	ResolvedLanguage Language `json:"resolved_language"`
}

// storedSettings 是写进 gui.json 的部分。
type storedSettings struct {
	ConnectOnLogin bool     `json:"connect_on_login"`
	Language       Language `json:"language"`

	// Initialized 为 false 表示第一次运行，需要按默认值开启登录自启。
	Initialized bool `json:"initialized"`
}

// SettingsService 的导出方法由 Wails 绑定给前端，前端用 "main.SettingsService.<方法名>" 调用。
type SettingsService struct {
	path      string
	loginItem loginItem

	// systemLanguages 在启动时读取一次，用于解析“跟随系统”。
	systemLanguages []string

	// onLanguageChange 在界面语言变化后通知托盘重建菜单文字。
	onLanguageChange func(Language)

	// mu 保护对 gui.json 的读改写：前端保存和启动初始化可能并发。
	mu sync.Mutex
}

// Get 返回当前设置。
func (s *SettingsService) Get() (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, err := loadStoredSettings(s.path)
	if err != nil {
		return Settings{}, err
	}

	return s.compose(stored)
}

// Save 保存设置并立即生效，返回保存后的完整设置。
// 登录后启动关闭时保留“登录后自动连接”的值，只是不会触发，重新开启后恢复。
func (s *SettingsService) Save(settings Settings) (Settings, error) {
	if !isValidLanguage(settings.Language) {
		return Settings{}, fmt.Errorf("invalid language %q", settings.Language)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	stored, err := loadStoredSettings(s.path)
	if err != nil {
		return Settings{}, err
	}
	current, err := s.compose(stored)
	if err != nil {
		return Settings{}, err
	}

	// 只在开关变化时改登记：没变时不重写，也避免登记不可用的平台上只改语言也报错。
	if settings.LaunchAtLogin != current.LaunchAtLogin {
		if err := s.setLaunchAtLogin(settings.LaunchAtLogin); err != nil {
			return Settings{}, err
		}
	}

	stored.ConnectOnLogin = settings.ConnectOnLogin
	stored.Language = settings.Language
	stored.Initialized = true
	if err := saveStoredSettings(s.path, stored); err != nil {
		return Settings{}, err
	}

	language := resolveLanguage(stored.Language, s.systemLanguages)
	if language != current.ResolvedLanguage && s.onLanguageChange != nil {
		s.onLanguageChange(language)
	}

	return s.compose(stored)
}

// initDefaults 第一次运行时开启登录自启，保持和旧版安装器一样的默认行为。
func (s *SettingsService) initDefaults() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, err := loadStoredSettings(s.path)
	if err != nil {
		return err
	}
	if stored.Initialized {
		return nil
	}

	// 登记失败也标记为已初始化：否则每次启动都会重试，用户在设置里关掉后也会被重新打开。
	enableErr := s.setLaunchAtLogin(true)

	stored.Language = LanguageSystem
	stored.Initialized = true
	if err := saveStoredSettings(s.path, stored); err != nil {
		return errors.Join(enableErr, err)
	}

	return enableErr
}

// resolvedLanguage 返回当前生效的界面语言；设置读不到时按系统语言。
func (s *SettingsService) resolvedLanguage() Language {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, err := loadStoredSettings(s.path)
	if err != nil {
		slog.Warn("load settings failed", "error", err)
	}

	return resolveLanguage(stored.Language, s.systemLanguages)
}

// shouldConnectOnLogin 判断本次登录自启是否需要自动连接。
func (s *SettingsService) shouldConnectOnLogin() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, err := loadStoredSettings(s.path)
	if err != nil {
		slog.Warn("load settings failed", "error", err)
		return false
	}

	return stored.ConnectOnLogin
}

// compose 合并文件里的设置和系统里的登录自启登记；调用方持有 mu。
func (s *SettingsService) compose(stored storedSettings) (Settings, error) {
	launchAtLogin := false
	if s.loginItem != nil {
		enabled, err := s.loginItem.isEnabled()
		if err != nil {
			return Settings{}, fmt.Errorf("read login item: %w", err)
		}
		launchAtLogin = enabled
	}

	language := stored.Language
	if language == "" {
		language = LanguageSystem
	}

	return Settings{
		LaunchAtLogin:    launchAtLogin,
		ConnectOnLogin:   stored.ConnectOnLogin,
		Language:         language,
		ResolvedLanguage: resolveLanguage(language, s.systemLanguages),
	}, nil
}

// setLaunchAtLogin 登记或取消登录自启；调用方持有 mu。
func (s *SettingsService) setLaunchAtLogin(enabled bool) error {
	if s.loginItem == nil {
		return errLoginItemUnavailable
	}

	if enabled {
		return s.loginItem.enable()
	}

	return s.loginItem.disable()
}

// loadStoredSettings 文件不存在时返回零值（Initialized 为 false），表示第一次运行。
func loadStoredSettings(path string) (storedSettings, error) {
	if path == "" {
		return storedSettings{}, errSettingsUnavailable
	}

	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return storedSettings{}, nil
	}
	if err != nil {
		return storedSettings{}, err
	}

	var stored storedSettings
	if err := json.Unmarshal(raw, &stored); err != nil {
		return storedSettings{}, fmt.Errorf("parse %s: %w", path, err)
	}

	return stored, nil
}

// saveStoredSettings 先写临时文件再改名，避免写到一半退出留下损坏的设置。
func saveStoredSettings(path string, settings storedSettings) error {
	if path == "" {
		return errSettingsUnavailable
	}

	raw, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), settingsDirMode); err != nil {
		return err
	}

	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, append(raw, '\n'), settingsFileMode); err != nil {
		return err
	}

	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return err
	}

	return nil
}

// settingsPath 返回当前用户的设置文件路径：Windows 在 %AppData%，macOS 在 ~/Library/Application Support。
func settingsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(dir, settingsDirName, settingsFileName), nil
}

func isValidLanguage(language Language) bool {
	return language == LanguageSystem || language == LanguageChinese || language == LanguageEnglish
}

// resolveLanguage 把用户的选择和系统语言列表解析成 zh 或 en：系统首选语言是中文才用中文。
// 读不到系统语言时用中文，和旧版界面一致。
func resolveLanguage(choice Language, systemLanguages []string) Language {
	if choice == LanguageChinese || choice == LanguageEnglish {
		return choice
	}

	if len(systemLanguages) == 0 {
		return LanguageChinese
	}

	if strings.HasPrefix(strings.ToLower(systemLanguages[0]), "zh") {
		return LanguageChinese
	}

	return LanguageEnglish
}
