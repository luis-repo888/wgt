package main

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// UserStats 是一个用户的实时统计，经管理 socket 发给 top / user list。
type UserStats struct {
	ID       string         `json:"id"`
	RxBytes  uint64         `json:"rx_bytes"`
	TxBytes  uint64         `json:"tx_bytes"`
	Sessions []SessionStats `json:"sessions"`
}

// SessionStats 是一条在线连接。
type SessionStats struct {
	Remote  string    `json:"remote"`
	Started time.Time `json:"started"`
}

// userTraffic 按用户累计字节数：Rx 是从客户端收到的（上行），Tx 是发给客户端的（下行）。
type userTraffic struct {
	rxBytes atomic.Uint64
	txBytes atomic.Uint64
}

// session 是一条在线连接；kick 关闭它的 WebSocket 和 UDP，让转发协程退出。
type session struct {
	userID  string
	remote  string
	started time.Time
	kick    func()
}

// sessionRegistry 记录所有在线连接和每个用户的累计流量，统计从 wgt-server 启动开始算。
type sessionRegistry struct {
	mu       sync.Mutex
	traffic  map[string]*userTraffic
	sessions map[*session]struct{}
}

func newSessionRegistry() *sessionRegistry {
	return &sessionRegistry{
		traffic:  make(map[string]*userTraffic),
		sessions: make(map[*session]struct{}),
	}
}

// open 登记一条新连接，返回它和这个用户的流量计数器。
func (r *sessionRegistry) open(userID string, remote string, kick func()) (*session, *userTraffic) {
	r.mu.Lock()
	defer r.mu.Unlock()

	traffic := r.traffic[userID]
	if traffic == nil {
		traffic = &userTraffic{}
		r.traffic[userID] = traffic
	}

	s := &session{userID: userID, remote: remote, started: time.Now(), kick: kick}
	r.sessions[s] = struct{}{}
	return s, traffic
}

// close 注销一条连接。
func (r *sessionRegistry) close(s *session) {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.sessions, s)
}

// kickRemovedUsers 断开所有不在 validUsers 里的用户的连接，并清掉它们的流量统计，返回断开的连接数。
func (r *sessionRegistry) kickRemovedUsers(validUsers map[string]bool) int {
	r.mu.Lock()
	var kicked []*session
	for s := range r.sessions {
		if !validUsers[s.userID] {
			kicked = append(kicked, s)
		}
	}

	for userID := range r.traffic {
		if !validUsers[userID] {
			delete(r.traffic, userID)
		}
	}
	r.mu.Unlock()

	// kick 会关闭连接，转发协程随后调用 close 注销，所以在锁外调用。
	for _, s := range kicked {
		s.kick()
	}

	return len(kicked)
}

// snapshot 按用户 ID 排序返回所有有过流量或在线的用户的统计。
func (r *sessionRegistry) snapshot() []UserStats {
	r.mu.Lock()
	defer r.mu.Unlock()

	byUser := make(map[string]*UserStats)
	for userID, traffic := range r.traffic {
		byUser[userID] = &UserStats{
			ID:       userID,
			RxBytes:  traffic.rxBytes.Load(),
			TxBytes:  traffic.txBytes.Load(),
			Sessions: []SessionStats{},
		}
	}

	for s := range r.sessions {
		stats := byUser[s.userID]
		if stats == nil {
			continue
		}
		stats.Sessions = append(stats.Sessions, SessionStats{Remote: s.remote, Started: s.started})
	}

	result := make([]UserStats, 0, len(byUser))
	for _, stats := range byUser {
		sort.Slice(stats.Sessions, func(i, j int) bool { return stats.Sessions[i].Started.Before(stats.Sessions[j].Started) })
		result = append(result, *stats)
	}

	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}
