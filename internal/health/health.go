package health

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/BeyondXinXin/modelpilot/internal/config"
	"github.com/BeyondXinXin/modelpilot/internal/runlog"
)

type Status string

const (
	HealthUnknown Status = "unknown"
	HealthOK      Status = "ok"
	HealthSlow    Status = "slow"
	HealthFailed  Status = "failed"
)

type Info struct {
	ProviderName string
	Status       Status
	Latency      time.Duration
	LastError    string
	UpdatedAt    time.Time
}

type Monitor struct {
	mu            sync.RWMutex
	statuses      map[string]Info
	providers     []config.Provider
	interval      time.Duration
	timeout       time.Duration
	slowThreshold time.Duration
	logger        *runlog.Logger
	subscribers   map[chan Info]struct{}
}

func New(cfg config.Config, logger *runlog.Logger) *Monitor {
	monitor := &Monitor{
		statuses:    make(map[string]Info),
		subscribers: make(map[chan Info]struct{}),
		logger:      logger,
	}
	monitor.UpdateConfig(cfg)
	return monitor
}

func (m *Monitor) UpdateConfig(cfg config.Config) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.providers = cfg.Providers
	m.interval = time.Duration(cfg.Health.IntervalSeconds) * time.Second
	m.timeout = time.Duration(cfg.Health.TimeoutSeconds) * time.Second
	m.slowThreshold = time.Duration(cfg.Health.SlowThresholdMs) * time.Millisecond
	// 配置变更后旧状态已不可信，重置为未知
	m.statuses = make(map[string]Info)
}

func (m *Monitor) Run(ctx context.Context) {
	m.checkAll()
	ticker := time.NewTicker(m.intervalValue())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.checkAll()
		}
	}
}

func (m *Monitor) checkAll() {
	m.mu.RLock()
	providers := make([]config.Provider, 0, len(m.providers))
	for _, provider := range m.providers {
		if provider.EnabledValue() {
			providers = append(providers, provider)
		}
	}
	m.mu.RUnlock()
	var waitGroup sync.WaitGroup
	for _, provider := range providers {
		waitGroup.Add(1)
		go func(provider config.Provider) {
			defer waitGroup.Done()
			info := m.check(provider)
			m.updateStatus(info)
			m.emit(info)
		}(provider)
	}
	waitGroup.Wait()
}

func (m *Monitor) check(provider config.Provider) Info {
	started := time.Now()
	info := Info{ProviderName: provider.Name, Status: HealthFailed, UpdatedAt: time.Now()}
	var err error
	if provider.HealthMode == config.HealthModeAPI {
		err = m.checkAPI(provider)
	} else {
		err = m.checkTCP(provider)
	}
	info.Latency = time.Since(started)
	if err != nil {
		info.Status = HealthFailed
		info.LastError = err.Error()
		return info
	}
	info.Status = HealthOK
	if info.Latency >= m.slowThresholdValue() {
		info.Status = HealthSlow
	}
	return info
}

func (m *Monitor) checkTCP(provider config.Provider) error {
	parsed, err := url.Parse(provider.BaseURL)
	if err != nil {
		return err
	}
	host := parsed.Host
	if !strings.Contains(host, ":") {
		if parsed.Scheme == "https" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	connection, err := net.DialTimeout("tcp", host, m.timeoutValue())
	if err != nil {
		return fmt.Errorf("连接失败: %w", err)
	}
	return connection.Close()
}

func (m *Monitor) checkAPI(provider config.Provider) error {
	client := &http.Client{Timeout: m.timeoutValue()}
	target := strings.TrimRight(provider.BaseURL, "/") + "/models"
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	if provider.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+provider.APIKey)
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("请求失败: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}
	return nil
}

func (m *Monitor) Status(name string) (Info, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	info, exists := m.statuses[name]
	return info, exists
}

func (m *Monitor) Statuses() []Info {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]Info, 0, len(m.providers))
	for _, provider := range m.providers {
		if info, exists := m.statuses[provider.Name]; exists {
			result = append(result, info)
		} else {
			result = append(result, Info{ProviderName: provider.Name, Status: HealthUnknown})
		}
	}
	return result
}

func (m *Monitor) Subscribe() (<-chan Info, func()) {
	channel := make(chan Info, 64)
	m.mu.Lock()
	m.subscribers[channel] = struct{}{}
	m.mu.Unlock()
	return channel, func() {
		m.mu.Lock()
		if _, exists := m.subscribers[channel]; exists {
			delete(m.subscribers, channel)
			close(channel)
		}
		m.mu.Unlock()
	}
}

func (m *Monitor) updateStatus(info Info) {
	m.mu.Lock()
	m.statuses[info.ProviderName] = info
	m.mu.Unlock()
	if m.logger != nil && info.Status == HealthFailed {
		m.logger.Servicef(info.ProviderName, "健康检测失败: %s", info.LastError)
	}
}

func (m *Monitor) emit(info Info) {
	m.mu.RLock()
	subscribers := make([]chan Info, 0, len(m.subscribers))
	for subscriber := range m.subscribers {
		subscribers = append(subscribers, subscriber)
	}
	m.mu.RUnlock()
	for _, subscriber := range subscribers {
		select {
		case subscriber <- info:
		default:
		}
	}
}

func (m *Monitor) intervalValue() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.interval
}

func (m *Monitor) timeoutValue() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.timeout
}

func (m *Monitor) slowThresholdValue() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.slowThreshold
}

func StatusLabel(status Status) string {
	switch status {
	case HealthOK:
		return "正常"
	case HealthSlow:
		return "慢"
	case HealthFailed:
		return "失败"
	default:
		return "未知"
	}
}
