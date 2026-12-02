package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"momo/internal/comm"
	"momo/internal/config"
	"momo/internal/plugin"
)

type Engine struct {
	cfgMgr   *config.Manager
	contacts *comm.ContactManager
	plugins  *plugin.Manager
	registry *comm.ChannelRegistry
	llm      *LLMClient
	brain    *Brain
	bus      *EventBus

	mu             sync.RWMutex
	sessions       map[string]*Session
	recentTraces   []TurnTrace
	dreamLogs      []DreamLogEntry
	inboundPlugins map[string][]string // convKey -> last on_inbound plugins ran

	dreamMu sync.Mutex
	seq     atomic.Int64
}

func NewEngine(
	cfgMgr *config.Manager,
	contacts *comm.ContactManager,
	plugins *plugin.Manager,
	registry *comm.ChannelRegistry,
) *Engine {
	if registry == nil {
		registry = comm.NewChannelRegistry()
	}
	cfg := cfgMgr.Get()
	llm := NewLLMClient(cfgMgr)
	brain := NewBrain(llm, cfg.Agent.Name)
	return &Engine{
		cfgMgr:         cfgMgr,
		contacts:       contacts,
		plugins:        plugins,
		registry:       registry,
		llm:            llm,
		brain:          brain,
		bus:            NewEventBus(),
		sessions:       make(map[string]*Session),
		inboundPlugins: make(map[string][]string),
	}
}

func (e *Engine) Bus() *EventBus                 { return e.bus }
func (e *Engine) Contacts() *comm.ContactManager { return e.contacts }
func (e *Engine) Plugins() *plugin.Manager       { return e.plugins }
func (e *Engine) Channels() *comm.ChannelRegistry { return e.registry }
func (e *Engine) Config() *config.Manager        { return e.cfgMgr }

func (e *Engine) nextID(prefix string) string {
	return fmt.Sprintf("%s_%d_%d", prefix, time.Now().UnixMilli(), e.seq.Add(1))
}

// HandleInbound receives a normalized inbound Message from any Channel.
func (e *Engine) HandleInbound(ctx context.Context, msg comm.Message) {
	if msg.ID == "" {
		msg.ID = e.nextID("msg")
	}
	if msg.Timestamp.IsZero() {
		msg.Timestamp = time.Now()
	}

	// Persist inbound message to conversation JSONL log
	if _, err := e.contacts.AppendLog(msg.ConvKey, msg); err != nil {
		log.Printf("[core] append inbound log error: %v", err)
	}
	e.bus.Publish("message", msg)

	// Hook 1: on_inbound (pass / drop / hold)
	res, ran := e.plugins.RunOnInbound(ctx, plugin.InboundInput{
		Message: msg,
	})
	if res.Action == "drop" {
		tr := TurnTrace{
			ID:              e.nextID("trace"),
			ConvKey:         msg.ConvKey,
			Channel:         msg.Channel,
			Timestamp:       time.Now(),
			Status:          "dropped",
			IncomingCount:   1,
			IncomingPreview: msg.TextSummary(),
			PluginsRun:      map[string][]string{"on_inbound": ran},
			Error:           res.Reason,
		}
		e.recordTrace(tr)
		return
	}
	if res.Message != nil {
		msg = *res.Message
	}

	e.mu.Lock()
	e.inboundPlugins[msg.ConvKey] = ran
	sess := e.getOrCreateSessionLocked(msg.ConvKey)
	e.mu.Unlock()

	// Always notify session on non-dropped inbound: cancels in-flight turn (barge-in) & resets idle timer.
	sess.NotifyInbound()

	// If an on_inbound plugin returned "hold" (e.g. debounce), it owns buffering and will call EmitBatch later.
	if res.Action == "hold" {
		return
	}

	sess.EnqueueBatch([]comm.Message{msg})
}

// EmitBatch implements plugin.CoreHost: submits a buffered batch of messages into the session Actor.
func (e *Engine) EmitBatch(convKey string, batch []comm.Message) {
	if convKey == "" || len(batch) == 0 {
		return
	}
	e.mu.Lock()
	sess := e.getOrCreateSessionLocked(convKey)
	e.mu.Unlock()
	sess.EnqueueBatch(batch)
}

func (e *Engine) getOrCreateSessionLocked(convKey string) *Session {
	if s, ok := e.sessions[convKey]; ok {
		return s
	}
	idleDurFn := func() time.Duration {
		mins := e.cfgMgr.Get().Dream.IdleMinutes
		if mins <= 0 {
			mins = 5
		}
		return time.Duration(mins) * time.Minute
	}
	s := NewSession(convKey, idleDurFn, e.processTurn, func(ck, reason string) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		_, _ = e.TriggerIdle(ctx, ck, reason, false)
	})
	e.sessions[convKey] = s
	return s
}

func (e *Engine) processTurn(ctx context.Context, convKey string, batch []comm.Message, tryMarkSent func() bool) {
	if len(batch) == 0 {
		return
	}
	start := time.Now()
	lastMsg := batch[len(batch)-1]

	var previewParts []string
	for _, m := range batch {
		previewParts = append(previewParts, m.TextSummary())
	}

	e.mu.RLock()
	inboundRan := append([]string(nil), e.inboundPlugins[convKey]...)
	e.mu.RUnlock()

	trace := TurnTrace{
		ID:              e.nextID("trace"),
		ConvKey:         convKey,
		Channel:         lastMsg.Channel,
		Timestamp:       start,
		Status:          "thinking",
		IncomingCount:   len(batch),
		IncomingPreview: strings.Join(previewParts, " / "),
		PluginsRun: map[string][]string{
			"on_inbound": inboundRan,
		},
	}

	if lastMsg.SenderID != "" {
		if p, err := e.contacts.GetPerson(lastMsg.SenderID); err == nil {
			trace.Person = p
		}
	}
	if lastMsg.GroupID != "" {
		if g, err := e.contacts.GetGroup(lastMsg.GroupID); err == nil {
			trace.Group = g
		}
	}
	if raw, ok := lastMsg.PlatformRaw["stranger_created"].(bool); ok && raw {
		trace.StrangerCreated = true
	}

	e.bus.Publish("trace", trace)

	finalize := func(status string, err error) {
		trace.Status = status
		trace.DurationMs = time.Since(start).Milliseconds()
		if err != nil {
			trace.Error = err.Error()
		}
		e.recordTrace(trace)
	}

	selfProf, err := e.contacts.GetSelf()
	if err != nil {
		finalize("error", fmt.Errorf("load self.md: %w", err))
		return
	}

	// Hook 2: before_think
	snippets, btRan := e.plugins.RunBeforeThink(ctx, plugin.BeforeThinkInput{
		ConvKey:  convKey,
		Channel:  lastMsg.Channel,
		PersonID: lastMsg.SenderID,
		GroupID:  lastMsg.GroupID,
		Messages: batch,
	})
	trace.PluginsRun["before_think"] = btRan

	recentLimit := e.cfgMgr.Get().Plugins.Builtin.MemoryInject.RecentMessages
	if recentLimit <= 0 {
		recentLimit = 20
	}
	recentLogs, _ := e.contacts.ReadRecentLogs(convKey, recentLimit)
	batchIDs := make(map[string]struct{}, len(batch))
	for _, m := range batch {
		batchIDs[m.ID] = struct{}{}
	}
	var history []comm.Message
	for _, m := range recentLogs {
		if _, isNew := batchIDs[m.ID]; !isNew {
			history = append(history, m)
		}
	}

	tools := e.plugins.AllTools()
	var toolHistory []ToolHistoryItem
	var finalDecision *PlannerDecision
	var finalRaw string

	// Planner Agent Loop (max 4 steps for use_tool)
	for step := 0; step < 4; step++ {
		if ctx.Err() != nil {
			finalize("interrupted", nil)
			return
		}
		dec, raw, planErr := e.brain.Plan(ctx, PlannerInput{
			ConvKey:        convKey,
			Channel:        lastMsg.Channel,
			IsGroup:        lastMsg.GroupID != "",
			SelfProfile:    selfProf.Content,
			PluginSnippets: snippets,
			RecentMessages: history,
			IncomingBatch:  batch,
			Tools:          tools,
			ToolHistory:    toolHistory,
		})
		if planErr != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				finalize("interrupted", nil)
				return
			}
			finalize("error", planErr)
			return
		}
		finalDecision = dec
		finalRaw = raw

		var ranTool bool
		for _, act := range dec.Actions {
			if strings.EqualFold(act.Type, "use_tool") && act.ToolName != "" {
				ranTool = true
				tRes, pluginName, tErr := e.plugins.RunTool(ctx, plugin.ToolCallInput{
					ConvKey:  convKey,
					ToolName: act.ToolName,
					Args:     act.Args,
				})
				outText := tRes.Output
				if tErr != nil {
					outText = "错误: " + tErr.Error()
				} else if tRes.Error != "" {
					outText = "错误: " + tRes.Error
				} else if act.ToolName == "update_person_profile" {
					e.bus.Publish("contacts_updated", map[string]any{
						"source":    "tool",
						"tool_name": act.ToolName,
						"conv_key":  convKey,
						"args":      act.Args,
					})
				}
				toolHistory = append(toolHistory, ToolHistoryItem{
					ToolName: act.ToolName,
					Args:     act.Args,
					Output:   outText,
					Plugin:   pluginName,
				})
			}
		}
		if !ranTool {
			break
		}
	}

	trace.PlannerRaw = finalRaw
	trace.PlannerDecision = finalDecision
	trace.ToolCalls = toolHistory

	if finalDecision == nil || len(finalDecision.Actions) == 0 {
		finalize("ignored", nil)
		return
	}

	var replyActions []PlannerAction
	for _, act := range finalDecision.Actions {
		if strings.EqualFold(act.Type, "reply") {
			replyActions = append(replyActions, act)
		}
	}
	if len(replyActions) == 0 {
		finalize("ignored", nil)
		return
	}

	agentName := e.cfgMgr.Get().Agent.Name
	var bsRanAll []string
	var replyTexts []string

	for _, act := range replyActions {
		if ctx.Err() != nil {
			finalize("interrupted", nil)
			return
		}

		targetConv, targetCh, targetPersonID, targetGroupID, platformTargetID := e.resolveTarget(lastMsg, act)

		replyText, err := e.brain.Reply(ctx, ReplyerInput{
			ConvKey:        targetConv,
			IsGroup:        targetGroupID != "",
			SelfProfile:    selfProf.Content,
			PluginSnippets: snippets,
			RecentMessages: history,
			IncomingBatch:  batch,
			Intent:         act.Intent,
			Thought:        finalDecision.Thought,
		})
		if err != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				finalize("interrupted", nil)
				return
			}
			finalize("error", err)
			return
		}
		if strings.TrimSpace(replyText) == "" {
			continue
		}
		replyTexts = append(replyTexts, replyText)

		// Hook 3: before_send
		bubbles, bsRan := e.plugins.RunBeforeSend(ctx, plugin.BeforeSendInput{
			ConvKey: targetConv,
			Channel: targetCh,
			Text:    replyText,
			Intent:  act.Intent,
		})
		bsRanAll = append(bsRanAll, bsRan...)

		rTrace := ReplyTrace{
			TargetConv:    targetConv,
			TargetChannel: targetCh,
			Intent:        act.Intent,
			ReplyerText:   replyText,
			Bubbles:       bubbles,
		}

		for _, bubble := range bubbles {
			if bubble.DelayMs > 0 {
				timer := time.NewTimer(time.Duration(bubble.DelayMs) * time.Millisecond)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					trace.Replies = append(trace.Replies, rTrace)
					trace.ReplyerText = strings.Join(replyTexts, "\n---\n")
					trace.PluginsRun["before_send"] = bsRanAll
					finalize("interrupted", nil)
					return
				}
			}

			// Linearizable barge-in gate: if cancelled before sending, abort without emitting.
			if tryMarkSent != nil && !tryMarkSent() {
				trace.Replies = append(trace.Replies, rTrace)
				trace.ReplyerText = strings.Join(replyTexts, "\n---\n")
				trace.PluginsRun["before_send"] = bsRanAll
				finalize("interrupted", nil)
				return
			}

			outMsg := comm.Message{
				ID:         e.nextID("bot"),
				Channel:    targetCh,
				ConvKey:    targetConv,
				SenderID:   "self",
				SenderName: agentName,
				IsSelf:     true,
				GroupID:    targetGroupID,
				Segments:   bubble.NormalizedSegments(),
				Timestamp:  time.Now(),
			}
			if _, err := e.contacts.AppendLog(targetConv, outMsg); err != nil {
				log.Printf("[core] append outbound log error: %v", err)
			}

			if ch, ok := e.registry.Get(targetCh); ok && ch != nil {
				if err := ch.Send(ctx, comm.SendRequest{
					ConvKey:          targetConv,
					TargetChannel:    targetCh,
					TargetPersonID:   targetPersonID,
					TargetGroupID:    targetGroupID,
					PlatformTargetID: platformTargetID,
					SenderName:       agentName,
					Bubble:           bubble,
				}); err != nil {
					log.Printf("[core] channel %s send error: %v", targetCh, err)
				}
			} else {
				log.Printf("[core] channel %q not found in registry; reply to %s was not delivered", targetCh, targetConv)
			}
			e.bus.Publish("message", outMsg)
			rTrace.SentCount++
		}
		trace.Replies = append(trace.Replies, rTrace)
	}

	trace.ReplyerText = strings.Join(replyTexts, "\n---\n")
	trace.PluginsRun["before_send"] = bsRanAll
	finalize("replied", nil)
}

func (e *Engine) resolveTarget(src comm.Message, act PlannerAction) (convKey, channel, personID, groupID, platformTargetID string) {
	convKey = src.ConvKey
	channel = src.Channel
	personID = src.SenderID
	groupID = src.GroupID

	if act.TargetPerson != "" && (act.TargetConv == "" || act.TargetConv != "current") {
		if p, err := e.contacts.GetPerson(act.TargetPerson); err == nil {
			personID = p.ID
			groupID = ""
			convKey = "dm:" + p.ID
			if tc := strings.TrimSpace(act.TargetChannel); tc != "" {
				if ch, ok := e.registry.Get(tc); ok && ch != nil {
					channel = ch.Name()
				}
			}
			if acc := p.PrimaryAccount(channel); acc != "" {
				platformTargetID = acc
			} else {
				for _, b := range p.AllBindings() {
					if ch, ok := e.registry.Get(b.Channel); ok && ch != nil {
						channel = ch.Name()
						platformTargetID = b.Account
						break
					}
				}
			}
			return
		}
	}

	// Only override channel when Planner specifies an actual registered channel name (e.g. "qq", "webchat").
	// Guards against LLM outputting "group" or a group_id in target_channel.
	if tc := strings.TrimSpace(act.TargetChannel); tc != "" {
		if ch, ok := e.registry.Get(tc); ok && ch != nil {
			channel = ch.Name()
		} else {
			log.Printf("[core] ignoring unknown planner target_channel %q, keeping source channel %q", tc, channel)
		}
	}
	if groupID != "" {
		if g, err := e.contacts.GetGroup(groupID); err == nil {
			platformTargetID = g.PrimaryAccount(channel)
		}
	} else if personID != "" {
		if p, err := e.contacts.GetPerson(personID); err == nil {
			platformTargetID = p.PrimaryAccount(channel)
		}
	}
	return
}

// TriggerIdle runs on_idle hooks for a conversation (or global deep_dream).
func (e *Engine) TriggerIdle(ctx context.Context, convKey string, reason string, force bool) (*plugin.DreamReport, error) {
	if reason == "" {
		reason = "manual"
	}
	results, _ := e.plugins.RunOnIdle(ctx, plugin.OnIdleInput{
		Reason:  reason,
		ConvKey: convKey,
		Force:   force,
	})
	for _, r := range results {
		if r.Handled {
			return &plugin.DreamReport{
				ConvKey:      convKey,
				Reason:       reason,
				Summary:      r.Summary,
				UpdatedFiles: r.UpdatedFiles,
			}, nil
		}
	}
	if force && convKey != "" {
		return e.RunDream(ctx, convKey, reason, true)
	}
	return &plugin.DreamReport{
		ConvKey:    convKey,
		Reason:     reason,
		Skipped:    true,
		SkipReason: "没有需要整理的新消息或做梦插件未启用",
	}, nil
}

// RunDream implements plugin.CoreHost: executes Memory brain over cursor-delta messages,
// atomically updates ONLY AI memory sections, and advances cursors.yaml.
func (e *Engine) RunDream(ctx context.Context, convKey string, reason string, force bool) (*plugin.DreamReport, error) {
	e.dreamMu.Lock()
	defer e.dreamMu.Unlock()

	cursor, err := e.contacts.GetCursor(convKey)
	if err != nil {
		return nil, err
	}
	newMsgs, latestLine, err := e.contacts.ReadLogsAfter(convKey, cursor.LastLine)
	if err != nil {
		return nil, err
	}

	minMsgs := e.cfgMgr.Get().Dream.MinNewMessages
	if minMsgs <= 0 {
		minMsgs = 3
	}
	if len(newMsgs) == 0 {
		rep := &plugin.DreamReport{
			ConvKey:     convKey,
			Reason:      reason,
			Skipped:     true,
			SkipReason:  "自上次复盘以来暂无新消息",
			NewMessages: 0,
			Summary:     "暂无新增对话，跳过做梦复盘。",
		}
		if force {
			e.recordDream(DreamLogEntry{
				ID:          e.nextID("dream"),
				ConvKey:     convKey,
				Reason:      reason,
				Timestamp:   time.Now(),
				NewMessages: 0,
				Skipped:     true,
				SkipReason:  rep.SkipReason,
				Summary:     rep.Summary,
			})
		}
		return rep, nil
	}
	if !force && len(newMsgs) < minMsgs {
		return &plugin.DreamReport{
			ConvKey:     convKey,
			Reason:      reason,
			Skipped:     true,
			SkipReason:  fmt.Sprintf("新增消息 %d 条，未达到门槛 %d 条", len(newMsgs), minMsgs),
			NewMessages: len(newMsgs),
		}, nil
	}

	peopleMap := make(map[string]*comm.Person)
	var group *comm.Group
	isGroup := strings.HasPrefix(convKey, "group:")
	if isGroup {
		gid := strings.TrimPrefix(convKey, "group:")
		if g, err := e.contacts.GetGroup(gid); err == nil {
			group = g
		}
	} else if strings.HasPrefix(convKey, "dm:") {
		pid := strings.TrimPrefix(convKey, "dm:")
		if p, err := e.contacts.GetPerson(pid); err == nil {
			peopleMap[p.ID] = p
		}
	}
	for _, m := range newMsgs {
		if !m.IsSelf && m.SenderID != "" && m.SenderID != "self" {
			if _, exists := peopleMap[m.SenderID]; !exists {
				if p, err := e.contacts.GetPerson(m.SenderID); err == nil {
					peopleMap[p.ID] = p
				}
			}
		}
	}

	dreamCh := ""
	for i := len(newMsgs) - 1; i >= 0; i-- {
		if c := strings.TrimSpace(newMsgs[i].Channel); c != "" {
			dreamCh = c
			break
		}
	}
	if dreamCh == "" {
		dreamCh = "webchat"
	}
	channelScope := comm.FormatMemoryScope(dreamCh, convKey)

	dreamOut, _, err := e.brain.Dream(ctx, DreamInput{
		ConvKey:      convKey,
		ChannelScope: channelScope,
		IsGroup:      isGroup,
		NewMessages:  newMsgs,
		People:       peopleMap,
		Group:        group,
	})
	if err != nil {
		entry := DreamLogEntry{
			ID:          e.nextID("dream"),
			ConvKey:     convKey,
			Reason:      reason,
			Timestamp:   time.Now(),
			NewMessages: len(newMsgs),
			Error:       err.Error(),
			Summary:     "做梦复盘失败：" + err.Error(),
		}
		e.recordDream(entry)
		return nil, err
	}

	var updatedFiles []string
	seenFiles := make(map[string]struct{})
	addUpdated := func(path string) {
		if path == "" {
			return
		}
		if _, exists := seenFiles[path]; !exists {
			seenFiles[path] = struct{}{}
			updatedFiles = append(updatedFiles, path)
		}
	}

	for pid, memBody := range dreamOut.PersonMemories {
		if strings.TrimSpace(memBody) == "" {
			continue
		}
		if path, err := e.contacts.UpdatePersonMemory(pid, memBody); err == nil {
			addUpdated(path)
		}
	}
	for pid, chMemBody := range dreamOut.PersonChannelMemories {
		if strings.TrimSpace(chMemBody) == "" {
			continue
		}
		if path, err := e.contacts.UpdatePersonChannelMemory(pid, channelScope, chMemBody); err == nil {
			addUpdated(path)
		}
	}

	identityIDs := make(map[string]struct{})
	for pid := range dreamOut.PersonNames {
		identityIDs[pid] = struct{}{}
	}
	for pid := range dreamOut.PersonAliases {
		identityIDs[pid] = struct{}{}
	}
	if len(identityIDs) > 0 {
		sortedIDs := make([]string, 0, len(identityIDs))
		for pid := range identityIDs {
			sortedIDs = append(sortedIDs, pid)
		}
		sort.Strings(sortedIDs)
		for _, pid := range sortedIDs {
			newName := strings.TrimSpace(dreamOut.PersonNames[pid])
			aliases := dreamOut.PersonAliases[pid]
			if newName == "" && len(aliases) == 0 {
				continue
			}
			before := peopleMap[pid]
			if updatedP, err := e.contacts.UpdatePersonIdentityByBot(pid, newName, aliases); err == nil && updatedP != nil {
				if before == nil || updatedP.Name != before.Name || len(updatedP.Aliases) != len(before.Aliases) {
					addUpdated(updatedP.FilePath)
				}
			}
		}
	}

	if group != nil && strings.TrimSpace(dreamOut.GroupMemory) != "" {
		if path, err := e.contacts.UpdateGroupMemory(group.ID, dreamOut.GroupMemory); err == nil {
			addUpdated(path)
		}
	}

	lastTs := newMsgs[len(newMsgs)-1].Timestamp
	if err := e.contacts.SetCursor(convKey, comm.CursorEntry{
		LastLine:      latestLine,
		LastTimestamp: lastTs,
		LastDreamAt:   time.Now(),
		LastSummary:   dreamOut.Summary,
	}); err != nil {
		log.Printf("[core] save dream cursor error: %v", err)
	}

	entry := DreamLogEntry{
		ID:           e.nextID("dream"),
		ConvKey:      convKey,
		Reason:       reason,
		Timestamp:    time.Now(),
		NewMessages:  len(newMsgs),
		Summary:      dreamOut.Summary,
		UpdatedFiles: updatedFiles,
	}
	e.recordDream(entry)
	e.bus.Publish("contacts_updated", map[string]any{"updated_files": updatedFiles, "conv_key": convKey})

	return &plugin.DreamReport{
		ConvKey:      convKey,
		Reason:       reason,
		NewMessages:  len(newMsgs),
		Summary:      dreamOut.Summary,
		UpdatedFiles: updatedFiles,
	}, nil
}

// CoreHost implementations for external plugins

func (e *Engine) LLMCall(ctx context.Context, role string, systemPrompt string, userContent string, imageURLs []string) (string, error) {
	if role == "" {
		role = "memory"
	}
	var msgs []ChatMessage
	if strings.TrimSpace(systemPrompt) != "" {
		msgs = append(msgs, ChatMessage{Role: "system", Text: systemPrompt})
	}
	msgs = append(msgs, ChatMessage{Role: "user", Text: userContent, ImageURLs: imageURLs})
	return e.llm.Chat(ctx, role, msgs)
}

func (e *Engine) ContactGet(kind string, id string) (map[string]any, error) {
	switch strings.ToLower(kind) {
	case "self":
		s, err := e.contacts.GetSelf()
		if err != nil {
			return nil, err
		}
		return map[string]any{"content": s.Content, "file_path": s.FilePath}, nil
	case "person":
		p, err := e.contacts.GetPerson(id)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"id":               p.ID,
			"name":             p.Name,
			"aliases":          p.Aliases,
			"relation":         p.Relation,
			"accounts":         p.Accounts,
			"bindings":         p.AllBindings(),
			"owner_notes":      p.OwnerNotes,
			"long_term_memory": p.LongTermMemory,
			"channel_memories": p.ChannelMemories,
		}, nil
	case "group":
		g, err := e.contacts.GetGroup(id)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"id":           g.ID,
			"name":         g.Name,
			"accounts":     g.Accounts,
			"bindings":     g.AllBindings(),
			"owner_notes":  g.OwnerNotes,
			"group_memory": g.GroupMemory,
		}, nil
	default:
		return nil, fmt.Errorf("unknown contact kind %q", kind)
	}
}

func (e *Engine) ProactiveSend(ctx context.Context, convKey string, channel string, intent string) error {
	if strings.TrimSpace(channel) == "" {
		channel = "webchat"
	} else {
		channel = comm.NormalizeChannelName(channel)
	}
	selfProf, err := e.contacts.GetSelf()
	if err != nil {
		return err
	}
	isGroup := strings.HasPrefix(convKey, "group:")
	var targetPersonID, targetGroupID, platformTargetID string
	if isGroup {
		targetGroupID = strings.TrimPrefix(convKey, "group:")
		if g, gErr := e.contacts.GetGroup(targetGroupID); gErr == nil {
			platformTargetID = g.PrimaryAccount(channel)
		}
	} else if strings.HasPrefix(convKey, "dm:") {
		targetPersonID = strings.TrimPrefix(convKey, "dm:")
		if p, pErr := e.contacts.GetPerson(targetPersonID); pErr == nil {
			platformTargetID = p.PrimaryAccount(channel)
		}
	}

	history, _ := e.contacts.ReadRecentLogs(convKey, 15)
	text, err := e.brain.Reply(ctx, ReplyerInput{
		ConvKey:        convKey,
		IsGroup:        isGroup,
		SelfProfile:    selfProf.Content,
		RecentMessages: history,
		Intent:         intent,
	})
	if err != nil {
		return err
	}
	bubbles, _ := e.plugins.RunBeforeSend(ctx, plugin.BeforeSendInput{
		ConvKey: convKey,
		Channel: channel,
		Text:    text,
		Intent:  intent,
	})
	agentName := e.cfgMgr.Get().Agent.Name
	ch, _ := e.registry.Get(channel)
	for _, b := range bubbles {
		outMsg := comm.Message{
			ID:         e.nextID("proactive"),
			Channel:    channel,
			ConvKey:    convKey,
			SenderID:   "self",
			SenderName: agentName,
			IsSelf:     true,
			GroupID:    targetGroupID,
			Segments:   b.NormalizedSegments(),
			Timestamp:  time.Now(),
		}
		_, _ = e.contacts.AppendLog(convKey, outMsg)
		if ch != nil {
			if sendErr := ch.Send(ctx, comm.SendRequest{
				ConvKey:          convKey,
				TargetChannel:    channel,
				TargetPersonID:   targetPersonID,
				TargetGroupID:    targetGroupID,
				PlatformTargetID: platformTargetID,
				SenderName:       agentName,
				Bubble:           b,
			}); sendErr != nil {
				log.Printf("[core] proactive send via channel %s error: %v", channel, sendErr)
				return sendErr
			}
		}
		e.bus.Publish("message", outMsg)
	}
	return nil
}

func (e *Engine) RecentTraces() []TurnTrace {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]TurnTrace, len(e.recentTraces))
	copy(out, e.recentTraces)
	return out
}

func (e *Engine) DreamLogs() []DreamLogEntry {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]DreamLogEntry, len(e.dreamLogs))
	copy(out, e.dreamLogs)
	return out
}

func (e *Engine) recordTrace(t TurnTrace) {
	e.mu.Lock()
	e.recentTraces = append(e.recentTraces, t)
	if len(e.recentTraces) > 50 {
		e.recentTraces = e.recentTraces[len(e.recentTraces)-50:]
	}
	e.mu.Unlock()
	e.bus.Publish("trace", t)
}

func (e *Engine) recordDream(d DreamLogEntry) {
	e.mu.Lock()
	e.dreamLogs = append(e.dreamLogs, d)
	if len(e.dreamLogs) > 50 {
		e.dreamLogs = e.dreamLogs[len(e.dreamLogs)-50:]
	}
	e.mu.Unlock()
	e.bus.Publish("dream", d)
}

func (e *Engine) Stop() {
	e.mu.Lock()
	sessions := make([]*Session, 0, len(e.sessions))
	for _, s := range e.sessions {
		sessions = append(sessions, s)
	}
	e.mu.Unlock()
	for _, s := range sessions {
		s.Stop()
	}
}
