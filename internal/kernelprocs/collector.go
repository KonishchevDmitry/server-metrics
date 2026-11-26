package kernelprocs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"

	logging "github.com/KonishchevDmitry/go-easy-logging"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/tklauser/go-sysconf"
	"go.uber.org/zap"

	"github.com/KonishchevDmitry/server-metrics/internal/cgroups"
)

const kworkers = "kworkers"

type Collector struct {
	logger         *zap.SugaredLogger
	clockFrequency float64

	lock          sync.Mutex
	processGroups map[string]*processGroup
}

var _ prometheus.Collector = &Collector{}

func NewCollector(logger *zap.SugaredLogger) (*Collector, error) {
	clockFrequency, err := sysconf.Sysconf(sysconf.SC_CLK_TCK)
	if err != nil {
		return nil, fmt.Errorf("Failed to get SC_CLK_TCK value: %w", err)
	}

	processGroups := make(map[string]*processGroup)
	for _, name := range []string{kworkers, "psimon"} {
		processGroups[name] = newProcessGroup(name)
	}

	return &Collector{
		logger:         logger,
		clockFrequency: float64(clockFrequency),
		processGroups:  processGroups,
	}, nil
}

func (c *Collector) Describe(descs chan<- *prometheus.Desc) {
	descs <- cpuUsageMetric
}

func (c *Collector) Collect(metrics chan<- prometheus.Metric) {
	ctx := logging.WithLogger(context.Background(), c.logger)

	if err := c.observe(ctx, metrics); err != nil {
		logging.L(ctx).Errorf("Failed to collect kernel CPU usage: %s.", err)
	}
}

func (c *Collector) observe(ctx context.Context, metrics chan<- prometheus.Metric) error {
	group := cgroups.NewGroup("/", nil)

	names := make(map[string]struct{}, len(c.processGroups))
	for name := range c.processGroups {
		names[name] = struct{}{}
	}

	processGroupUsage := make(map[string]map[int]uint64, len(c.processGroups))

	pids, exists, err := group.PIDs()
	if err != nil {
		return err
	} else if !exists {
		return fmt.Errorf("%q is not mounted", group.Path())
	}

	logging.L(ctx).Debugf("Kernel CPU usage:")

	c.lock.Lock()
	defer c.lock.Unlock()

	for _, pid := range pids {
		path := fmt.Sprintf("/proc/%d/stat", pid)

		data, err := os.ReadFile(path)
		if err != nil {
			var errno syscall.Errno
			if !errors.As(err, &errno) {
				return err
			}

			switch errno {
			case syscall.ESRCH:
			case syscall.ENOENT:
				if _, err := os.Stat("/proc/self/stat"); err != nil {
					if os.IsNotExist(err) {
						return errors.New("/proc is not mounted")
					}
					return err
				}
			default:
				return err
			}

			continue
		}

		stat, ok := parseProcStat(data)
		if !ok {
			logging.L(ctx).Errorf("%q has an unexpected data: %q.", path, string(data))
			continue
		}

		processGroup, ok := c.processGroups[stat.name]
		// kworkers change their names to describe the current task
		if !ok && strings.HasPrefix(stat.name, "kworker/") {
			processGroup, ok = c.processGroups[kworkers], true
		}
		if ok {
			pidUsage, ok := processGroupUsage[processGroup.name]
			if !ok {
				pidUsage = make(map[int]uint64)
				processGroupUsage[processGroup.name] = pidUsage
			}
			pidUsage[pid] = stat.usage
			continue
		} else if stat.usage == 0 {
			continue
		}

		if _, ok := names[stat.name]; ok {
			logging.L(ctx).Errorf("Got a duplicated kernel process name: %q.", stat.name)
			continue
		}
		names[stat.name] = struct{}{}

		usage := float64(stat.usage) / c.clockFrequency
		logging.L(ctx).Debugf("* #%d (%s): %v", pid, stat.name, usage)
		metrics <- prometheus.MustNewConstMetric(cpuUsageMetric, prometheus.CounterValue, usage, stat.name)
	}

	for name, group := range c.processGroups {
		clockUsage := group.collect(ctx, processGroupUsage[name])
		usage := float64(clockUsage) / float64(c.clockFrequency)
		logging.L(ctx).Debugf("* %s: %v", name, usage)
		metrics <- prometheus.MustNewConstMetric(cpuUsageMetric, prometheus.CounterValue, usage, name)
	}

	return nil
}

type processGroup struct {
	name       string
	pidUsage   map[int]uint64
	totalUsage uint64
}

func newProcessGroup(name string) *processGroup {
	return &processGroup{name: name}
}

func (g *processGroup) collect(ctx context.Context, pidUsage map[int]uint64) uint64 {
	for pid, usage := range pidUsage {
		prevUsage, ok := g.pidUsage[pid]
		if !ok {
			continue
		} else if usage < prevUsage {
			logging.L(ctx).Errorf("Got CPU usage decrease for #%d (%s).", pid, g.name)
			continue
		}
		g.totalUsage += usage - prevUsage
	}

	g.pidUsage = pidUsage
	return g.totalUsage
}

type procStat struct {
	name  string
	usage uint64
}

// https://man7.org/linux/man-pages/man5/proc_pid_stat.5.html
func parseProcStat(data []byte) (procStat, bool) {
	nameStart := bytes.IndexByte(data, '(')
	nameEnd := bytes.LastIndexByte(data, ')')

	if nameStart == -1 || nameEnd < nameStart {
		return procStat{}, false
	}

	const statShift = 2
	statValues := bytes.Split(data[nameEnd:], []byte(" "))

	stimePos := 15 - statShift
	if len(statValues) <= stimePos {
		return procStat{}, false
	}

	stime, err := strconv.ParseUint(string(statValues[stimePos]), 10, 64)
	if err != nil {
		return procStat{}, false
	}

	return procStat{
		name:  string(data[nameStart+1 : nameEnd]),
		usage: stime,
	}, true
}
