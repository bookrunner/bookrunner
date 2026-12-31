package notify

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	defaultConfigDir = "/etc/bookrunner/notifications"
	defaultSecretDir = "/etc/bookrunner/notification-secrets"
	pollEvery        = 5 * time.Second
	reloadEvery      = 10 * time.Second
)

// Notifier sends finished-run and pause events to configured receivers.
type Notifier struct {
	Client      client.Client
	Namespace   string
	Cluster     string
	ConfigDir   string
	SecretDir   string
	Now         func() time.Time
	PollEvery   time.Duration
	ReloadEvery time.Duration

	mu      sync.Mutex
	cfg     *Config
	present bool
	loops   map[string]context.CancelFunc
	blocked map[string]struct{}
}

// NeedLeaderElection makes only the leader send notifications.
func (n *Notifier) NeedLeaderElection() bool { return true }

// Start watches the configuration and runs one loop per receiver.
func (n *Notifier) Start(ctx context.Context) error {
	if n.ConfigDir == "" {
		n.ConfigDir = defaultConfigDir
	}
	if n.SecretDir == "" {
		n.SecretDir = defaultSecretDir
	}
	if n.PollEvery == 0 {
		n.PollEvery = pollEvery
	}
	if n.ReloadEvery == 0 {
		n.ReloadEvery = reloadEvery
	}
	n.loops = map[string]context.CancelFunc{}
	n.blocked = map[string]struct{}{}
	n.reload(true)
	ticker := time.NewTicker(n.ReloadEvery)
	defer ticker.Stop()
	defer n.stopLoops()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			n.reload(false)
		}
	}
}

func (n *Notifier) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

func (n *Notifier) reload(startup bool) {
	cfg, present, err := loadConfig(n.ConfigDir)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.present = present
	if !present {
		old := n.cfg
		n.cfg = nil
		n.stopLoopsLocked()
		n.blocked = map[string]struct{}{}
		clearNotificationMetrics(old)
		return
	}
	if err != nil {
		log.Printf("notification configuration is invalid")
		setConfigValid(false, true)
		if startup || n.cfg == nil {
			n.cfg = nil
			n.stopLoopsLocked()
		}
		return
	}
	if sameConfig(n.cfg, cfg) {
		if len(n.blocked) == 0 {
			setConfigValid(true, true)
		}
		return
	}
	old := n.cfg
	n.cfg = cfg
	if len(n.blocked) == 0 {
		setConfigValid(true, true)
	}
	seedDropped(cfg.Receivers)
	n.syncLoopsLocked(old, cfg)
}

func (n *Notifier) syncLoopsLocked(old, cfg *Config) {
	wanted := map[string]Receiver{}
	for _, recv := range cfg.Receivers {
		wanted[recv.Name] = recv
	}
	for name, cancel := range n.loops {
		if _, ok := wanted[name]; !ok {
			cancel()
			delete(n.loops, name)
			delete(n.blocked, name)
			deleteReceiverSeries(name)
		}
	}
	if old != nil {
		for _, recv := range old.Receivers {
			if _, ok := wanted[recv.Name]; !ok {
				deleteReceiverSeries(recv.Name)
			}
		}
	}
	for name := range wanted {
		if _, ok := n.loops[name]; ok {
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		n.loops[name] = cancel
		go n.runReceiver(ctx, name)
	}
}

func (n *Notifier) stopLoops() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.stopLoopsLocked()
}

func (n *Notifier) stopLoopsLocked() {
	for name, cancel := range n.loops {
		cancel()
		delete(n.loops, name)
	}
}

func (n *Notifier) current() *Config {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.cfg
}

func (n *Notifier) setReceiverBlocked(name string, blocked bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.blocked == nil {
		n.blocked = map[string]struct{}{}
	}
	if blocked {
		n.blocked[name] = struct{}{}
		return
	}
	delete(n.blocked, name)
}

func (n *Notifier) anyReceiverBlocked() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.blocked) > 0
}

func (n *Notifier) listObjects(ctx context.Context) ([]v1alpha1.RunbookExecution, []v1alpha1.Runbook, error) {
	var executions v1alpha1.RunbookExecutionList
	if err := n.Client.List(ctx, &executions, client.InNamespace(n.Namespace)); err != nil {
		return nil, nil, err
	}
	var runbooks v1alpha1.RunbookList
	if err := n.Client.List(ctx, &runbooks, client.InNamespace(n.Namespace)); err != nil {
		return nil, nil, err
	}
	return executions.Items, runbooks.Items, nil
}
