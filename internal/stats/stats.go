package stats

import (
	"sync"
	"sync/atomic"
	"time"
)

type Global struct {
	Requests       int64
	Successes      int64
	Failures       int64
	AverageLatency time.Duration
}

type ProviderRow struct {
	Name           string
	Requests       int64
	Successes      int64
	Failures       int64
	AverageLatency time.Duration
}

type providerStat struct {
	requests   atomic.Int64
	successes  atomic.Int64
	failures   atomic.Int64
	latencySum atomic.Int64
}

type Collector struct {
	requests   atomic.Int64
	successes  atomic.Int64
	failures   atomic.Int64
	latencySum atomic.Int64
	mu         sync.Mutex
	providers  map[string]*providerStat
}

func New() *Collector {
	return &Collector{providers: make(map[string]*providerStat)}
}

func (c *Collector) Record(name string, success bool, latency time.Duration) {
	milliseconds := latency.Milliseconds()
	c.requests.Add(1)
	c.latencySum.Add(milliseconds)
	if success {
		c.successes.Add(1)
	} else {
		c.failures.Add(1)
	}
	c.mu.Lock()
	stat, exists := c.providers[name]
	if !exists {
		stat = &providerStat{}
		c.providers[name] = stat
	}
	c.mu.Unlock()
	stat.requests.Add(1)
	stat.latencySum.Add(milliseconds)
	if success {
		stat.successes.Add(1)
	} else {
		stat.failures.Add(1)
	}
}

func (c *Collector) Global() Global {
	requests := c.requests.Load()
	return Global{
		Requests:       requests,
		Successes:      c.successes.Load(),
		Failures:       c.failures.Load(),
		AverageLatency: average(requests, c.latencySum.Load()),
	}
}

func (c *Collector) ProviderRow(name string) ProviderRow {
	c.mu.Lock()
	stat, exists := c.providers[name]
	c.mu.Unlock()
	if !exists {
		return ProviderRow{Name: name}
	}
	return ProviderRow{
		Name:           name,
		Requests:       stat.requests.Load(),
		Successes:      stat.successes.Load(),
		Failures:       stat.failures.Load(),
		AverageLatency: average(stat.requests.Load(), stat.latencySum.Load()),
	}
}

func (c *Collector) Reset() {
	c.requests.Store(0)
	c.successes.Store(0)
	c.failures.Store(0)
	c.latencySum.Store(0)
	c.mu.Lock()
	c.providers = make(map[string]*providerStat)
	c.mu.Unlock()
}

func average(count int64, totalMilliseconds int64) time.Duration {
	if count <= 0 {
		return 0
	}
	return time.Duration(totalMilliseconds/count) * time.Millisecond
}
