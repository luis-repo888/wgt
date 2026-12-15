package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"wgt/internal/config"
	"wgt/internal/ipc"
)

const (
	serversDirName = "servers"
	stateFileName  = "state.json"
	serverFileExt  = ".json"

	// legacyConfigName 是单服务器版本的配置文件，首次启动时迁移为一个服务器条目。
	legacyConfigName = "client.json"

	// legacyBackupSuffix 加在迁移后的旧配置文件名后面，原文件保留作备份。
	legacyBackupSuffix = ".migrated"
)

var errServerNotFound = errors.New("server not found")

// serverStore 管理配置目录：每台服务器一个 servers/<name>.json，state.json 记录上次连接的服务器。
// 调用方（daemon）在自己的锁内使用它，这里不再加锁。
type serverStore struct {
	dir string
}

// storeState 是 state.json 的内容。
type storeState struct {
	LastServer string `json:"last_server"`
}

func newServerStore(dir string) *serverStore {
	return &serverStore{dir: dir}
}

func (s *serverStore) serverPath(name string) string {
	return filepath.Join(s.dir, serversDirName, name+serverFileExt)
}

// list 按名字排序返回所有服务器；配置损坏的条目也列出来，方便用户删除。
func (s *serverStore) list() ([]ipc.ServerSummary, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, serversDirName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var servers []ipc.ServerSummary
	for _, entry := range entries {
		name, isServer := strings.CutSuffix(entry.Name(), serverFileExt)
		if entry.IsDir() || !isServer || !config.ValidServerName(name) {
			continue
		}

		summary := ipc.ServerSummary{Name: name}
		cfg, err := s.load(name)
		if err != nil {
			summary.Error = err.Error()
		} else {
			summarizeServer(&summary, cfg)
		}
		servers = append(servers, summary)
	}

	sort.Slice(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
	return servers, nil
}

// load 读取并校验一台服务器的配置。
func (s *serverStore) load(name string) (*config.ClientConfig, error) {
	if !config.ValidServerName(name) {
		return nil, fmt.Errorf("invalid server name %q", name)
	}

	cfg, err := config.LoadClient(s.serverPath(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", errServerNotFound, name)
	}

	return cfg, err
}

// save 校验后原子写入一台服务器的配置，同名时覆盖；name 为空时取 URL 里的域名。返回实际使用的名字。
func (s *serverStore) save(name string, raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("empty config")
	}

	cfg, err := config.ParseClient(raw)
	if err != nil {
		return "", err
	}

	if name == "" {
		name = defaultServerName(cfg)
	}

	if !config.ValidServerName(name) {
		return "", fmt.Errorf("invalid server name %q: use letters, digits, '.', '_' or '-'", name)
	}

	if err := writeFileAtomic(s.serverPath(name), raw); err != nil {
		return "", err
	}

	return name, nil
}

// remove 删除一台服务器；删的是上次连接的服务器时一并清掉记录。
func (s *serverStore) remove(name string) error {
	if !config.ValidServerName(name) {
		return fmt.Errorf("invalid server name %q", name)
	}

	err := os.Remove(s.serverPath(name))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", errServerNotFound, name)
	}
	if err != nil {
		return err
	}

	if s.readState().LastServer == name {
		return s.setLastServer("")
	}

	return nil
}

// rename 把服务器从 oldName 改名为 newName，新名字已被占用时报错；同步更新上次连接的记录。
// 先确认新名字可用再改，改名用 os.Rename，同一目录内是原子操作。
func (s *serverStore) rename(oldName string, newName string) error {
	if !config.ValidServerName(newName) {
		return fmt.Errorf("invalid server name %q: use letters, digits, '.', '_' or '-'", newName)
	}

	if fileExists(s.serverPath(newName)) {
		return fmt.Errorf("%w: %s", errServerExists, newName)
	}

	if err := os.Rename(s.serverPath(oldName), s.serverPath(newName)); err != nil {
		return err
	}

	if s.readState().LastServer == oldName {
		return s.setLastServer(newName)
	}

	return nil
}

// lastServer 返回上次连接的服务器；没有记录（或记录的已被删除）但只有一台时返回这一台。
func (s *serverStore) lastServer() string {
	last := s.readState().LastServer
	if last != "" && fileExists(s.serverPath(last)) {
		return last
	}

	servers, err := s.list()
	if err == nil && len(servers) == 1 {
		return servers[0].Name
	}

	return ""
}

// setLastServer 记录上次连接的服务器。
func (s *serverStore) setLastServer(name string) error {
	raw, err := json.Marshal(storeState{LastServer: name})
	if err != nil {
		return err
	}

	return writeFileAtomic(filepath.Join(s.dir, stateFileName), raw)
}

// readState 读取 state.json；文件不存在或损坏时当作没有记录，不影响连接。
func (s *serverStore) readState() storeState {
	var state storeState

	raw, err := os.ReadFile(filepath.Join(s.dir, stateFileName))
	if err != nil {
		return state
	}

	if err := json.Unmarshal(raw, &state); err != nil {
		slog.Warn("ignoring invalid state file", "error", err)
		return storeState{}
	}

	return state
}

// migrateLegacy 把旧版 client.json 移成 servers/<域名>.json，原文件改名保留作备份。
// 旧配置无效时不迁移、保留原样，只记录日志：用户重新导入即可。
func (s *serverStore) migrateLegacy() error {
	legacyPath := filepath.Join(s.dir, legacyConfigName)
	raw, err := os.ReadFile(legacyPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	name, err := s.save("", raw)
	if err != nil {
		slog.Warn("legacy client config not migrated", "path", legacyPath, "error", err)
		return nil
	}

	if err := s.setLastServer(name); err != nil {
		return err
	}

	if err := os.Rename(legacyPath, legacyPath+legacyBackupSuffix); err != nil {
		return err
	}

	slog.Info("legacy client config migrated", "server", name)
	return nil
}

// defaultServerName 用 URL 的主机名作为服务器名。
func defaultServerName(cfg *config.ClientConfig) string {
	target, err := url.Parse(cfg.Transport.URL)
	if err != nil {
		return ""
	}

	return target.Hostname()
}

// writeFileAtomic 先写临时文件再改名，进程中途退出也不会留下半个配置文件。
func writeFileAtomic(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), configDirMode); err != nil {
		return err
	}

	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, raw, configFileMode); err != nil {
		return err
	}

	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return err
	}

	return nil
}
