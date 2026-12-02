package launcher

import (
	"context"
	"fmt"
	"log"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"momo/internal/comm"
	"momo/internal/comm/qq"
	"momo/internal/comm/webchat"
	"momo/internal/config"
	"momo/internal/core"
	"momo/internal/dashboard"
	"momo/internal/plugin"
	"momo/internal/plugin/builtin"
)

type dashboardBackendAdapter struct {
	engine *core.Engine
	runCtx context.Context
}

func (a *dashboardBackendAdapter) Contacts() *comm.ContactManager  { return a.engine.Contacts() }
func (a *dashboardBackendAdapter) Config() *config.Manager         { return a.engine.Config() }
func (a *dashboardBackendAdapter) Channels() *comm.ChannelRegistry { return a.engine.Channels() }
func (a *dashboardBackendAdapter) Plugins() *plugin.Manager        { return a.engine.Plugins() }
func (a *dashboardBackendAdapter) RecentTraces() any               { return a.engine.RecentTraces() }
func (a *dashboardBackendAdapter) DreamLogs() any                  { return a.engine.DreamLogs() }

func (a *dashboardBackendAdapter) RestartChannel(name string) error {
	runCtx := a.runCtx
	if runCtx == nil {
		runCtx = context.Background()
	}
	return a.engine.Channels().RestartChannel(runCtx, name, a.engine.HandleInbound)
}

func (a *dashboardBackendAdapter) TriggerDream(ctx context.Context, convKey string, force bool) (any, error) {
	return a.engine.TriggerIdle(ctx, convKey, "manual", force)
}

func (a *dashboardBackendAdapter) SubscribeEvents() (<-chan dashboard.StreamEvent, func()) {
	sub := a.engine.Bus().Subscribe()
	out := make(chan dashboard.StreamEvent, 64)
	done := make(chan struct{})
	go func() {
		defer close(out)
		for {
			select {
			case <-done:
				return
			case ev, ok := <-sub:
				if !ok {
					return
				}
				select {
				case out <- dashboard.StreamEvent{
					Type:      ev.Type,
					Data:      ev.Data,
					Timestamp: ev.Timestamp,
				}:
				default:
				}
			}
		}
	}()
	return out, func() {
		close(done)
		a.engine.Bus().Unsubscribe(sub)
	}
}

func (a *dashboardBackendAdapter) PublishEvent(evType string, info any) {
	a.engine.Bus().Publish(evType, info)
}

func Run(ctx context.Context, configPath string) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfgMgr, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	cfg := cfgMgr.Get()
	log.Printf("[launcher] starting momo (agent=%s, data_dir=%s, config=%s)", cfg.Agent.Name, cfg.Agent.DataDir, configPath)

	contacts, err := comm.NewContactManager(cfg.Agent.DataDir)
	if err != nil {
		return fmt.Errorf("init contacts: %w", err)
	}

	registry := comm.NewChannelRegistry()
	pluginMgr := plugin.NewManager()
	engine := core.NewEngine(cfgMgr, contacts, pluginMgr, registry)

	// Register builtin plugins (live config-backed)
	pluginMgr.Register(builtin.NewDebouncePlugin(cfgMgr, engine))
	pluginMgr.Register(builtin.NewMemoryInjectPlugin(cfgMgr, contacts))
	pluginMgr.Register(builtin.NewHumanSplitPlugin(cfgMgr))
	pluginMgr.Register(builtin.NewDreamMemoryPlugin(cfgMgr, engine))

	// Load external subprocess plugins from plugins/*
	if err := pluginMgr.LoadExternalDir(cfg.Plugins.Dir, engine); err != nil {
		log.Printf("[launcher] scan external plugins dir %s: %v", cfg.Plugins.Dir, err)
	}

	// Register chat channels uniformly into ChannelRegistry
	webChatCh := webchat.NewChannel(
		cfg.Channels.WebChat.Enabled,
		nil,
		webchat.WithConfig(cfgMgr),
		webchat.WithContacts(contacts),
		webchat.WithEventPublisher(engine.Bus().Publish),
	)
	registry.Register(webChatCh)
	registry.Register(qq.NewChannel(
		cfgMgr,
		qq.WithContacts(contacts),
		qq.WithEventPublisher(engine.Bus().Publish),
	))

	if err := registry.StartAll(ctx, engine.HandleInbound); err != nil {
		pluginMgr.CloseAll()
		return fmt.Errorf("start channels: %w", err)
	}

	// Start decoupled Launcher Web Dashboard
	var dashSrv *dashboard.Server
	if cfg.Dashboard.Enabled {
		dashSrv = dashboard.NewServer(&dashboardBackendAdapter{
			engine: engine,
			runCtx: ctx,
		})
		if err := dashSrv.Start(); err != nil {
			registry.StopAll(ctx)
			pluginMgr.CloseAll()
			return fmt.Errorf("start dashboard: %w", err)
		}
	}

	// Optional daily deep-dream ticker (e.g. "0 4 * * *")
	if strings.TrimSpace(cfg.Dream.DeepDreamCron) != "" {
		go runDeepDreamClock(ctx, cfg.Dream.DeepDreamCron, engine)
	}

	log.Printf("[launcher] momo is ready. Press Ctrl+C to stop.")
	<-ctx.Done()
	log.Printf("[launcher] shutting down gracefully...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if dashSrv != nil {
		if err := dashSrv.Stop(shutdownCtx); err != nil {
			log.Printf("[launcher] stop dashboard error: %v", err)
		}
	}
	registry.StopAll(shutdownCtx)
	engine.Stop()
	pluginMgr.CloseAll()
	log.Printf("[launcher] shutdown complete.")
	return nil
}

// runDeepDreamClock supports simple 5-field daily cron expressions like "0 4 * * *".
func runDeepDreamClock(ctx context.Context, expr string, engine *core.Engine) {
	fields := strings.Fields(expr)
	if len(fields) < 2 {
		return
	}
	targetMin, err1 := strconv.Atoi(fields[0])
	targetHour, err2 := strconv.Atoi(fields[1])
	if err1 != nil || err2 != nil {
		return
	}

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	var lastRunDate string
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			dateKey := now.Format("2006-01-02")
			if now.Hour() == targetHour && now.Minute() == targetMin && lastRunDate != dateKey {
				lastRunDate = dateKey
				log.Printf("[launcher] triggering scheduled deep_dream (%s)", expr)
				dCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				_, _ = engine.TriggerIdle(dCtx, "", "deep_dream", false)
				cancel()
			}
		}
	}
}
