'use strict';

const RELATION_PRESETS = ['陌生人', '朋友', '大学室友', '同事', '家人', '重要联系人'];

const state = {
  agentName: '毛毛',
  dataDir: './data',
  dashboardAddr: '',
  authRequired: false,

  // Navigation & Route state
  activeView: 'overview',      // 'overview' | 'comm' | 'plugins' | 'settings'
  commTab: 'chat',             // 'chat' | 'contacts'
  activeChatChannel: '',       // channel name e.g. 'webchat' | 'qq'
  activePluginDetail: '',      // plugin name when inside #/plugins/<name>
  pluginFilter: 'all',         // 'all' | 'builtin' | 'external'
  externalConfigMode: 'form',  // 'form' | 'yaml'
  externalManifest: null,      // ExternalManifestView cache for active external plugin

  // Backend data snapshots
  channels: [],
  channelSettings: null,
  plugins: [],
  builtinPluginConfig: null,
  conversations: [],
  people: [],
  groups: [],
  traces: [],
  dreamLogs: [],
  llmSettings: null,
  dreamSettings: null,

  // Chat state
  activeConvKey: '',
  messagesByKey: {},           // `${channel}::${conv_key}` -> Message[]
  pendingImageDataURL: '',
  groupSpeakerAccount: 'user_zhangsan',
  groupSpeakerName: '张三',

  // Contacts state
  contactSearch: '',
  selectedContact: { kind: 'self', id: 'self' }, // kind: 'self' | 'person' | 'group'
  contactViewMode: 'visual',   // 'visual' | 'markdown'
  contactDraft: null,          // mutable visual editor draft for person/group
  contactDirty: false,
  cardRawCache: { path: '', content: '' },

  // Channel modal state
  editingChannelName: '',

  // SSE
  sse: null,
  suppressHashSync: false,
};

const $ = (id) => document.getElementById(id);

function esc(s) {
  return String(s ?? '').replace(/[&<>"']/g, (c) => ({
    '&': '&amp;',
    '<': '&lt;',
    '>': '&gt;',
    '"': '&quot;',
    "'": '&#39;',
  }[c]));
}

function normalizeChannel(ch) {
  const s = String(ch || '').trim().toLowerCase();
  if (s === 'webui') return 'webchat';
  return s;
}

function showToast(msg) {
  const t = $('toast');
  if (!t) return;
  t.textContent = msg;
  t.classList.add('show');
  clearTimeout(t._timer);
  t._timer = setTimeout(() => t.classList.remove('show'), 2800);
}

async function api(url, opts = {}) {
  const res = await fetch(url, {
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json', ...(opts.headers || {}) },
    ...opts,
  });
  if (res.status === 401 && url !== '/api/login') {
    showLoginOverlay();
    throw new Error('unauthorized');
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
  return data;
}

function openModal(id) {
  const el = $(id);
  if (el) el.classList.add('show');
}

function closeModal(id) {
  const el = $(id);
  if (el) el.classList.remove('show');
}

function closeAllModals() {
  document.querySelectorAll('.overlay.show').forEach((el) => {
    if (el.id !== 'loginOverlay') el.classList.remove('show');
  });
}

function showLoginOverlay() {
  if (state.sse) {
    state.sse.close();
    state.sse = null;
  }
  openModal('loginOverlay');
  setTimeout(() => {
    const pw = $('loginPassword');
    if (pw) pw.focus();
  }, 50);
}

function hideLoginOverlay() {
  closeModal('loginOverlay');
  $('loginError').style.display = 'none';
  $('loginPassword').value = '';
}

// ============================================================
// Hash Routing & View Switching
// ============================================================

function computeHash() {
  if (state.activeView === 'comm') {
    if (state.commTab === 'contacts') return '#/comm/contacts';
    return state.activeChatChannel
      ? `#/comm/chat/${encodeURIComponent(state.activeChatChannel)}`
      : '#/comm/chat';
  }
  if (state.activeView === 'plugins') {
    return state.activePluginDetail
      ? `#/plugins/${encodeURIComponent(state.activePluginDetail)}`
      : '#/plugins';
  }
  if (state.activeView === 'settings') return '#/settings';
  return '#/overview';
}

function syncHash() {
  if (state.suppressHashSync) return;
  const target = computeHash();
  if (window.location.hash !== target) {
    history.replaceState(null, '', target);
  }
}

function applyHashRoute(hashStr) {
  const raw = (hashStr || window.location.hash || '').replace(/^#\/?/, '').trim();
  const parts = raw ? raw.split('/').map((s) => decodeURIComponent(s)) : [];
  state.suppressHashSync = true;
  try {
    const head = parts[0] || 'overview';
    if (head === 'comm') {
      state.activeView = 'comm';
      if (parts[1] === 'contacts') {
        state.commTab = 'contacts';
      } else {
        state.commTab = 'chat';
        if (parts[2]) state.activeChatChannel = normalizeChannel(parts[2]);
      }
    } else if (head === 'plugins') {
      state.activeView = 'plugins';
      state.activePluginDetail = parts[1] || '';
    } else if (head === 'settings') {
      state.activeView = 'settings';
    } else {
      state.activeView = 'overview';
    }
    applyActiveViewDOM();
  } finally {
    state.suppressHashSync = false;
  }
}

function applyActiveViewDOM() {
  document.querySelectorAll('.nav-btn').forEach((b) => {
    b.classList.toggle('active', b.dataset.nav === state.activeView);
  });
  document.querySelectorAll('.view').forEach((v) => {
    v.classList.toggle('active', v.id === 'view-' + state.activeView);
  });

  // Comm sub-tabs
  document.querySelectorAll('[data-comm-tab]').forEach((b) => {
    b.classList.toggle('active', b.dataset.commTab === state.commTab);
  });
  $('comm-chat').classList.toggle('active', state.commTab === 'chat');
  $('comm-contacts').classList.toggle('active', state.commTab === 'contacts');

  // Plugins list vs detail
  const inDetail = Boolean(state.activePluginDetail);
  $('plugins-list-view').classList.toggle('active', !inDetail);
  $('plugin-detail-view').classList.toggle('active', inDetail);

  syncHash();

  if (state.activeView === 'comm' && state.commTab === 'chat') {
    ensureActiveChatChannel();
    renderChatWorkspace();
  } else if (state.activeView === 'comm' && state.commTab === 'contacts') {
    renderContactsList();
    renderContactDetail();
    if (state.selectedContact.kind === 'self' || state.contactViewMode === 'markdown') {
      loadRawCard(state.selectedContact.kind, state.selectedContact.id);
    }
  } else if (state.activeView === 'plugins') {
    if (state.activePluginDetail) {
      openPluginDetail(state.activePluginDetail, false);
    } else {
      renderPluginsList();
    }
  }
}

function navigateTo(view, opts = {}) {
  state.activeView = view;
  if (view === 'comm') {
    if (opts.commTab) state.commTab = opts.commTab;
    if (opts.channel) state.activeChatChannel = normalizeChannel(opts.channel);
  }
  if (view === 'plugins') {
    state.activePluginDetail = opts.plugin || '';
  }
  applyActiveViewDOM();
}

// ============================================================
// Boot & State Loading
// ============================================================

async function checkAuthAndBoot() {
  try {
    const st = await api('/api/auth/status');
    state.authRequired = !!st.auth_required;
    if (st.agent_name) {
      state.agentName = st.agent_name;
      $('loginTitle').textContent = `momo · ${st.agent_name} 控制台`;
      $('loginAvatar').textContent = st.agent_name.slice(0, 1);
    }
    $('btnLogout').style.display = state.authRequired ? '' : 'none';
    if (st.auth_required && !st.authenticated) {
      showLoginOverlay();
      return;
    }
    hideLoginOverlay();
    applyHashRoute(window.location.hash);
    await loadState(false);
    connectSSE();
  } catch (e) {
    console.error('boot error:', e);
  }
}

async function loadState(preserveSelection = false) {
  const data = await api('/api/state');
  state.agentName = data.agent_name || '毛毛';
  state.dataDir = data.data_dir || './data';
  state.dashboardAddr = data.dashboard_addr || '';
  state.authRequired = !!data.auth_required;
  state.channels = data.channels || [];
  state.channelSettings = data.channel_settings || state.channelSettings;
  state.plugins = data.plugins || [];
  state.builtinPluginConfig = data.builtin_plugin_config || null;
  state.conversations = data.conversations || [];
  state.people = data.people || [];
  state.groups = data.groups || [];
  state.traces = (data.traces || []).slice().reverse();
  state.dreamLogs = (data.dream_logs || []).slice().reverse();
  state.llmSettings = data.llm_settings || null;
  state.dreamSettings = data.dream_settings || null;

  // Update Rail chrome
  document.title = `momo · ${state.agentName} 控制台`;
  $('railAgentName').textContent = `${state.agentName} · momo`;
  $('railAvatar').textContent = state.agentName.slice(0, 1);
  $('thinkingText').textContent = `${state.agentName}正在阅读消息并思考...`;
  $('btnLogout').style.display = state.authRequired ? '' : 'none';

  const onlineCh = state.channels.filter((c) => c.status === 'online').length;
  $('navOverviewBadge').textContent = `${onlineCh}/${state.channels.length}`;
  $('navCommBadge').textContent = state.conversations.length;
  $('navPluginsBadge').textContent = state.plugins.filter((p) => p.status === 'running').length;

  renderAPIStatus();
  renderOverview();
  renderSettings();
  renderDebounceHint();
  renderSpeakerOptions();

  ensureActiveChatChannel();
  renderChatWorkspace(preserveSelection);

  if (state.activePluginDetail) {
    renderPluginDetail(false);
  } else {
    renderPluginsList();
  }

  renderContactsList();
  if (!state.contactDirty) {
    refreshSelectedContactDraft();
    renderContactDetail();
  }
}

function renderAPIStatus() {
  const ok = !!(state.llmSettings && state.llmSettings.api_key_configured);
  $('apiDot').className = ok ? 'dot ok' : 'dot warn';
  $('apiStatusLabel').textContent = ok
    ? `模型: ${state.llmSettings.model}`
    : '未配置 API Key';
}

function renderDebounceHint() {
  const db = state.builtinPluginConfig && state.builtinPluginConfig.debounce;
  const el = $('debounceHint');
  if (!el) return;
  if (!db || !db.enabled || db.wait_ms <= 0) {
    el.textContent = '防抖插件已关闭 · 每条消息立即进入思考';
  } else {
    el.textContent = `防抖插件运行中 (${db.wait_ms}ms) · 连发多条合并思考，新消息可打断未发完气泡`;
  }
}

// ============================================================
// MODULE 1: Overview & Channels
// ============================================================

const CHANNEL_STATUS_META = {
  online: { label: '在线', pill: 'ok', dot: 'ok' },
  connecting: { label: '连接中', pill: 'blue', dot: 'blue' },
  disabled: { label: '未启用', pill: '', dot: '' },
  unconfigured: { label: '缺少凭证', pill: 'warn', dot: 'warn' },
  stopped: { label: '已停止', pill: 'warn', dot: 'warn' },
  error: { label: '异常', pill: 'err', dot: 'err' },
  planned: { label: '待接入', pill: 'purple', dot: '' },
};

function getChannelStatusMeta(status) {
  return CHANNEL_STATUS_META[status] || { label: status || '未知', pill: '', dot: '' };
}

function getChannelUI(ch) {
  const ui = (ch && ch.ui) || {};
  return {
    show_in_chat: !!ui.show_in_chat,
    allow_web_input: !!ui.allow_web_input,
    allow_image_upload: !!ui.allow_image_upload,
    allow_identity_new: !!ui.allow_identity_new,
    read_only_hint: ui.read_only_hint || '',
  };
}

function renderOverview() {
  const onlineCh = state.channels.filter((c) => c.status === 'online').length;
  const runningPl = state.plugins.filter((p) => p.status === 'running').length;
  const completedDreams = state.dreamLogs.filter((d) => !d.skipped && !d.error).length;

  $('kpiGrid').innerHTML = `
    <div class="kpi-card">
      <div class="kpi-label"><span>在线渠道</span><span class="dot ${onlineCh > 0 ? 'ok' : 'warn'}"></span></div>
      <div class="kpi-val">${onlineCh} <span class="hint-text" style="font-size:15px;font-weight:500;">/ ${state.channels.length}</span></div>
      <div class="kpi-sub">已挂载于 ChannelRegistry</div>
    </div>
    <div class="kpi-card">
      <div class="kpi-label"><span>运行中插件</span><span class="dot ${runningPl > 0 ? 'blue' : ''}"></span></div>
      <div class="kpi-val">${runningPl} <span class="hint-text" style="font-size:15px;font-weight:500;">/ ${state.plugins.length}</span></div>
      <div class="kpi-sub">内置与外部子进程插件</div>
    </div>
    <div class="kpi-card">
      <div class="kpi-label"><span>通讯录档案</span></div>
      <div class="kpi-val">${state.people.length} 人 · ${state.groups.length} 群</div>
      <div class="kpi-sub">跨渠道统一身份与分层记忆</div>
    </div>
    <div class="kpi-card">
      <div class="kpi-label"><span>累计做梦复盘</span></div>
      <div class="kpi-val">${completedDreams}</div>
      <div class="kpi-sub">由 dream_memory 插件维护</div>
    </div>
  `;

  $('channelCountPill').textContent = `${state.channels.length} 个渠道`;

  const cardsHTML = state.channels.map((ch) => {
    const st = getChannelStatusMeta(ch.status);
    const ui = getChannelUI(ch);
    const capsHTML = Object.entries(ch.capabilities || {})
      .filter(([, v]) => v)
      .map(([k]) => `<span class="pill blue">${esc(k)}</span>`)
      .join('');

    let uiDeclBadge = '';
    if (ui.allow_web_input) {
      uiDeclBadge = `<span class="pill ok">声明: 网页可对话</span>`;
    } else if (ui.show_in_chat) {
      uiDeclBadge = `<span class="pill slate">声明: 网页只读旁观</span>`;
    }

    const enterBtn = ui.show_in_chat
      ? `<button class="btn btn-sm btn-primary" type="button" data-enter-channel="${esc(ch.name)}">${ui.allow_web_input ? '进入对话' : '进入旁观'}</button>`
      : '';

    const configurable = ch.name === 'webchat' || ch.name === 'qq';
    const configBtn = configurable
      ? `<button class="btn btn-sm" type="button" data-config-channel="${esc(ch.name)}">配置渠道</button>`
      : '';

    return `
      <div class="card">
        <div class="card-head">
          <div class="card-title">
            <span class="dot ${st.dot}"></span>
            <span>${esc(ch.display_name || ch.name)}</span>
            <span class="mono hint-text">(${esc(ch.name)})</span>
          </div>
          <span class="pill ${st.pill}">${esc(st.label)}</span>
        </div>
        <div class="hint-text">${esc(ch.description || '')}</div>
        <div class="kv-row">
          <span class="pill">${esc(ch.kind || 'channel')}</span>
          ${uiDeclBadge}
          ${capsHTML}
        </div>
        <div class="card-footer">
          <span class="hint-text">${ch.enabled ? '已启用' : '已停用'}</span>
          <div style="display:flex;gap:8px;align-items:center;">
            ${configBtn}
            ${enterBtn}
          </div>
        </div>
      </div>
    `;
  }).join('');

  $('channelCards').innerHTML = cardsHTML + `
    <div class="card card-dashed">
      <div class="card-head">
        <div class="card-title">扩展更多渠道</div>
        <span class="pill">ChannelRegistry</span>
      </div>
      <div class="hint-text">实现 <code>comm.Channel</code> 接口并声明 <code>ChannelUISpec</code> 后挂载至启动器，控制台会自动根据其声明呈现为「网页可对话」或「只读旁观」标签，无需改动前端代码。</div>
    </div>
  `;

  $('channelCards').querySelectorAll('[data-enter-channel]').forEach((btn) => {
    btn.addEventListener('click', () => {
      navigateTo('comm', { commTab: 'chat', channel: btn.dataset.enterChannel });
    });
  });
  $('channelCards').querySelectorAll('[data-config-channel]').forEach((btn) => {
    btn.addEventListener('click', () => openChannelConfigModal(btn.dataset.configChannel));
  });
}

function openChannelConfigModal(channelName) {
  state.editingChannelName = channelName;
  const ch = state.channels.find((c) => c.name === channelName);
  const body = $('chModalBody');

  if (channelName === 'webchat') {
    const wcCfg = (state.channelSettings && state.channelSettings.webchat) || { enabled: !!(ch && ch.enabled) };
    $('chModalTitle').textContent = '配置渠道 · WebChat 网页对话';
    $('chModalSub').textContent = '控制内置 WebChat 模拟渠道的启用状态，保存后热更新。';
    body.innerHTML = `
      <div class="alert-box blue">
        WebChat 渠道声明了 <code>allow_web_input: true</code>，启用后可在「通讯器 → 对话」直接与${esc(state.agentName)}单聊、模拟群聊并发送图片。
      </div>
      <label class="switch">
        <input type="checkbox" id="chCfgWebChatEnabled" ${wcCfg.enabled ? 'checked' : ''}>
        <span>启用 WebChat 网页对话渠道</span>
      </label>
    `;
    openModal('channelConfigModal');
    return;
  }

  if (channelName === 'qq') {
    const qq = (state.channelSettings && state.channelSettings.qq) || {
      enabled: !!(ch && ch.enabled),
      app_id: '',
      client_secret_configured: false,
      client_secret_hint: '',
      mode: 'websocket',
      send_mode: 'proactive',
      passive_fallback: true,
      sandbox: false,
      webhook_addr: '0.0.0.0:8080',
      webhook_path: '/qq/webhook',
      verify_signature: true,
    };
    const mode = qq.mode || 'websocket';
    const sendMode = qq.send_mode || 'proactive';
    const passiveFallback = qq.passive_fallback !== false;
    const verifySig = qq.verify_signature !== false;

    $('chModalTitle').textContent = '配置渠道 · QQ 官方机器人';
    $('chModalSub').textContent = '保存后原子写回 config.yaml 并自动热重启 QQ 渠道连接。';
    body.innerHTML = `
      <div class="card-head" style="padding:10px 12px;border:1px solid var(--border);border-radius:10px;background:var(--panel-alt);">
        <div>
          <div style="font-weight:600;font-size:13.5px;">启用 QQ 渠道</div>
          <div class="hint-text">关闭后将立即断开 WebSocket / 停止 Webhook 监听</div>
        </div>
        <label class="switch">
          <input type="checkbox" id="chCfgQQEnabled" ${qq.enabled ? 'checked' : ''}>
        </label>
      </div>

      <div class="field-row-2">
        <div class="field">
          <label for="chCfgQQAppID">App ID</label>
          <input id="chCfgQQAppID" type="text" value="${esc(qq.app_id || '')}" placeholder="QQ 开放平台机器人 AppID">
        </div>
        <div class="field">
          <label for="chCfgQQSecret">
            <span>Client Secret</span>
            <span class="hint-text">${qq.client_secret_configured ? `已配置 (${esc(qq.client_secret_hint || '****')})` : '未配置'}</span>
          </label>
          <input id="chCfgQQSecret" type="password" placeholder="留空保持当前密钥不变">
        </div>
      </div>

      <div class="field-row-2">
        <div class="field">
          <label for="chCfgQQMode">接入模式 (mode)</label>
          <select id="chCfgQQMode">
            <option value="websocket" ${mode === 'websocket' ? 'selected' : ''}>WebSocket 长连接 (websocket)</option>
            <option value="webhook" ${mode === 'webhook' ? 'selected' : ''}>Webhook 回调 (webhook)</option>
          </select>
        </div>
        <div class="field">
          <label for="chCfgQQSendMode">发信策略 (send_mode)</label>
          <select id="chCfgQQSendMode">
            <option value="proactive" ${sendMode === 'proactive' ? 'selected' : ''}>默认主动发消息 (proactive)</option>
            <option value="passive_first" ${sendMode === 'passive_first' ? 'selected' : ''}>优先被动回复 (passive_first)</option>
          </select>
        </div>
      </div>

      <div style="display:flex;flex-wrap:wrap;gap:18px;padding:4px 2px;">
        <label class="check-row">
          <input type="checkbox" id="chCfgQQPassiveFallback" ${passiveFallback ? 'checked' : ''}>
          <span>主动失败时降级被动回复 (passive_fallback)</span>
        </label>
        <label class="check-row">
          <input type="checkbox" id="chCfgQQSandbox" ${qq.sandbox ? 'checked' : ''}>
          <span>沙箱环境 (sandbox)</span>
        </label>
      </div>

      <div id="chCfgQQWebhookBox" style="display:${mode === 'webhook' ? 'flex' : 'none'};flex-direction:column;gap:10px;padding:12px;border-radius:10px;border:1px solid var(--accent-border);background:var(--accent-soft);">
        <div style="font-weight:700;font-size:13px;color:var(--accent-hover);">Webhook 回调参数</div>
        <div class="field-row-2">
          <div class="field">
            <label for="chCfgQQWebhookAddr">监听地址 (webhook_addr)</label>
            <input id="chCfgQQWebhookAddr" type="text" value="${esc(qq.webhook_addr || '0.0.0.0:8080')}" placeholder="0.0.0.0:8080">
          </div>
          <div class="field">
            <label for="chCfgQQWebhookPath">回调路径 (webhook_path)</label>
            <input id="chCfgQQWebhookPath" type="text" value="${esc(qq.webhook_path || '/qq/webhook')}" placeholder="/qq/webhook">
          </div>
        </div>
        <label class="check-row">
          <input type="checkbox" id="chCfgQQVerifySig" ${verifySig ? 'checked' : ''}>
          <span>校验 Ed25519 请求签名 (verify_signature)</span>
        </label>
      </div>
    `;

    const modeSel = $('chCfgQQMode');
    modeSel.addEventListener('change', () => {
      $('chCfgQQWebhookBox').style.display = modeSel.value === 'webhook' ? 'flex' : 'none';
    });

    openModal('channelConfigModal');
  }
}

async function submitChannelConfig(e) {
  e.preventDefault();
  const chName = state.editingChannelName;
  if (!chName) return;

  let payload = { channel: chName };
  if (chName === 'webchat') {
    payload.enabled = $('chCfgWebChatEnabled').checked;
  } else if (chName === 'qq') {
    payload = {
      channel: 'qq',
      enabled: $('chCfgQQEnabled').checked,
      app_id: $('chCfgQQAppID').value.trim(),
      client_secret: $('chCfgQQSecret').value.trim(),
      mode: $('chCfgQQMode').value,
      send_mode: $('chCfgQQSendMode').value,
      passive_fallback: $('chCfgQQPassiveFallback').checked,
      sandbox: $('chCfgQQSandbox').checked,
      webhook_addr: $('chCfgQQWebhookAddr').value.trim(),
      webhook_path: $('chCfgQQWebhookPath').value.trim(),
      verify_signature: $('chCfgQQVerifySig').checked,
    };
  }

  const btn = $('chModalSaveBtn');
  btn.disabled = true;
  try {
    const res = await api('/api/channels/config', {
      method: 'POST',
      body: JSON.stringify(payload),
    });
    if (res.channels) state.channels = res.channels;
    if (res.channel_settings) state.channelSettings = res.channel_settings;
    closeModal('channelConfigModal');
    showToast(res.warning
      ? `渠道 ${chName} 配置已保存，但重启提示: ${res.warning}`
      : `渠道 ${chName} 配置已保存并热生效`);
    await loadState(true);
  } catch (err) {
    showToast('保存渠道配置失败: ' + err.message);
  } finally {
    btn.disabled = false;
  }
}

// ============================================================
// MODULE 2A: Communicator -> Chat (Declarative Channels)
// ============================================================

function getChatChannels() {
  return state.channels.filter((c) => c.ui && c.ui.show_in_chat);
}

function getActiveChatChannelObj() {
  const list = getChatChannels();
  return list.find((c) => c.name === state.activeChatChannel) || list[0] || null;
}

function ensureActiveChatChannel() {
  const list = getChatChannels();
  if (!list.length) {
    state.activeChatChannel = '';
    return;
  }
  if (!list.some((c) => c.name === state.activeChatChannel)) {
    state.activeChatChannel = list[0].name;
  }
}

function getConversationChannels(conv) {
  if (Array.isArray(conv.channels) && conv.channels.length > 0) {
    return conv.channels.map(normalizeChannel);
  }
  // Fallback inference from person/group bindings & accounts
  const set = new Set();
  const entity = conv.kind === 'group'
    ? state.groups.find((g) => g.id === conv.id)
    : state.people.find((p) => p.id === conv.id);

  if (entity) {
    for (const b of (entity.bindings || [])) {
      if (b.channel) set.add(normalizeChannel(b.channel));
    }
    for (const k of Object.keys(entity.accounts || {})) {
      set.add(normalizeChannel(k));
    }
    for (const k of Object.keys(entity.extra_accounts || {})) {
      set.add(normalizeChannel(k));
    }
  }
  if (conv.webchat_account || conv.platform_group) {
    set.add('webchat');
  }
  return Array.from(set);
}

function getBoundAccountHint(conv, channelName) {
  const target = normalizeChannel(channelName);
  if (conv && conv.channel_accounts && conv.channel_accounts[target]) {
    return conv.channel_accounts[target];
  }
  const entity = conv.kind === 'group'
    ? state.groups.find((g) => g.id === conv.id)
    : state.people.find((p) => p.id === conv.id);

  if (entity) {
    const found = (entity.bindings || []).find((b) => normalizeChannel(b.channel) === target);
    if (found && found.account) return found.account;
    if (entity.accounts) {
      if (entity.accounts[target]) return entity.accounts[target];
      if (target === 'webchat' && entity.accounts.webui) return entity.accounts.webui;
    }
  }
  if (target === 'webchat') {
    return conv.webchat_account || conv.platform_group || '';
  }
  return '';
}

function getFilteredConversationsForActiveChannel() {
  const ch = getActiveChatChannelObj();
  if (!ch) return [];
  const chName = normalizeChannel(ch.name);
  return state.conversations.filter((c) => getConversationChannels(c).includes(chName));
}

function renderChatChannelTabs() {
  const list = getChatChannels();
  const bar = $('chatChannelTabs');
  if (!list.length) {
    bar.innerHTML = `<span class="hint-text">当前没有声明在通讯器中展示的渠道</span>`;
    return;
  }

  bar.innerHTML = list.map((ch) => {
    const ui = getChannelUI(ch);
    const st = getChannelStatusMeta(ch.status);
    const active = ch.name === state.activeChatChannel ? 'active' : '';
    const roBadge = !ui.allow_web_input ? `<span class="channel-tab-ro">只读</span>` : '';
    return `
      <button class="channel-tab ${active}" type="button" data-chat-channel="${esc(ch.name)}">
        <span class="dot ${st.dot}"></span>
        <span>${esc(ch.display_name || ch.name)}</span>
        ${roBadge}
      </button>
    `;
  }).join('');

  bar.querySelectorAll('[data-chat-channel]').forEach((btn) => {
    btn.addEventListener('click', () => {
      state.activeChatChannel = btn.dataset.chatChannel;
      syncHash();
      renderChatWorkspace(false);
    });
  });
}

function renderChatWorkspace(preserveConv = true) {
  renderChatChannelTabs();
  const ch = getActiveChatChannelObj();
  const ui = getChannelUI(ch);

  // Sidebar header & "+ 身份" button driven declaratively by allow_identity_new
  $('chatSidebarTitle').textContent = ch ? `${ch.display_name || ch.name}` : '会话列表';
  $('btnNewIdentityChat').style.display = ui.allow_identity_new ? '' : 'none';

  // Bottom composer vs read-only banner driven 100% by allow_web_input
  if (ch && ui.allow_web_input) {
    $('composerWrap').style.display = '';
    $('readOnlyBanner').classList.remove('show');
    $('btnUploadImg').style.display = ui.allow_image_upload ? '' : 'none';
    $('composerChannelLabel').textContent = `${ch.display_name || ch.name}${ui.allow_image_upload ? ' · 多模态看图' : ''}`;
  } else {
    $('composerWrap').style.display = 'none';
    $('readOnlyBanner').classList.add('show');
    $('readOnlyHintText').textContent = (ch && ui.read_only_hint)
      || '当前渠道为只读旁观模式，不支持从网页发消息';
  }

  // Filter conversations for active channel
  const convs = getFilteredConversationsForActiveChannel();
  const listEl = $('chatConvList');

  if (!convs.length) {
    const chLabel = ch ? (ch.display_name || ch.name) : '当前渠道';
    listEl.innerHTML = `<div class="empty-state">当前渠道暂无会话，当 ${esc(chLabel)} 收到私聊或群聊消息后会自动出现在这里。</div>`;
    state.activeConvKey = '';
    updateChatHeader();
    renderMessages();
    renderTraces();
    return;
  }

  // Keep or pick first conversation
  if (!preserveConv || !state.activeConvKey || !convs.some((c) => c.conv_key === state.activeConvKey)) {
    state.activeConvKey = convs[0].conv_key;
    loadMessagesForActive();
  }

  listEl.innerHTML = convs.map((c) => {
    const active = c.conv_key === state.activeConvKey ? 'active' : '';
    const icon = c.kind === 'group' ? '群' : (c.title || '?').slice(0, 1);
    const accHint = getBoundAccountHint(c, ch.name);
    const subParts = [c.subtitle || (c.kind === 'group' ? '群聊' : '私聊')];
    if (accHint) subParts.push(accHint);
    return `
      <div class="conv-item ${active}" data-conv="${esc(c.conv_key)}">
        <div class="conv-badge">${esc(icon)}</div>
        <div class="conv-meta">
          <div class="conv-title">${esc(c.title)}</div>
          <div class="conv-sub">${esc(subParts.join(' · '))}</div>
        </div>
      </div>
    `;
  }).join('');

  listEl.querySelectorAll('.conv-item').forEach((node) => {
    node.addEventListener('click', () => selectConversation(node.dataset.conv));
  });

  updateChatHeader();
  renderMessages();
  renderTraces();
}

function getActiveConv() {
  return state.conversations.find((c) => c.conv_key === state.activeConvKey) || null;
}

function updateChatHeader() {
  const conv = getActiveConv();
  const ch = getActiveChatChannelObj();
  const ui = getChannelUI(ch);

  if (!conv) {
    $('chatTitle').textContent = '选择一个会话';
    $('chatConvKey').textContent = '-';
    $('chatKindPill').style.display = 'none';
    $('btnJumpToContact').style.display = 'none';
    $('speakerBar').style.display = 'none';
    return;
  }

  $('chatTitle').textContent = conv.title;
  $('chatConvKey').textContent = `${conv.conv_key}${ch ? ' · ' + ch.name : ''}`;
  $('chatKindPill').style.display = '';
  $('chatKindPill').textContent = conv.kind === 'group' ? '群聊' : '私聊';
  $('chatKindPill').className = conv.kind === 'group' ? 'pill purple' : 'pill blue';
  $('btnJumpToContact').style.display = '';

  const showSpeaker = conv.kind === 'group' && ui.allow_identity_new;
  $('speakerBar').style.display = showSpeaker ? 'flex' : 'none';
}

function renderSpeakerOptions() {
  const sel = $('speakerSelect');
  if (!sel) return;
  const opts = [];
  const seen = new Set();
  for (const p of state.people) {
    const acc = (p.accounts && (p.accounts.webchat || p.accounts.webui))
      || ((p.bindings || []).find((b) => normalizeChannel(b.channel) === 'webchat') || {}).account
      || ('user_' + p.id);
    seen.add(acc);
    opts.push({ acc, name: p.name, label: `${p.name} (${acc})` });
  }
  if (!seen.has('user_lisi')) {
    opts.push({ acc: 'user_lisi', name: '李四', label: '李四 (未建档·触发陌生人)' });
  }
  opts.push({ acc: '__new_stranger__', name: '随机路人', label: '+ 随机新陌生人...' });

  sel.innerHTML = opts.map((o) =>
    `<option value="${esc(o.acc)}" data-name="${esc(o.name)}">${esc(o.label)}</option>`
  ).join('');

  if (opts.some((o) => o.acc === state.groupSpeakerAccount)) {
    sel.value = state.groupSpeakerAccount;
  } else if (opts.length) {
    state.groupSpeakerAccount = opts[0].acc;
    state.groupSpeakerName = opts[0].name;
    sel.value = opts[0].acc;
  }
}

function msgCacheKey(channelName, convKey) {
  return `${normalizeChannel(channelName)}::${convKey}`;
}

async function selectConversation(convKey) {
  state.activeConvKey = convKey;
  renderChatWorkspace(true);
  await loadMessagesForActive();
}

async function loadMessagesForActive() {
  const ch = getActiveChatChannelObj();
  if (!ch || !state.activeConvKey) return;
  const chName = normalizeChannel(ch.name);
  const convKey = state.activeConvKey;
  try {
    const url = `/api/messages?conv_key=${encodeURIComponent(convKey)}&channel=${encodeURIComponent(chName)}`;
    const data = await api(url);
    state.messagesByKey[msgCacheKey(chName, convKey)] = data.messages || [];
    if (state.activeConvKey === convKey && normalizeChannel(state.activeChatChannel) === chName) {
      renderMessages();
    }
  } catch (e) {
    console.warn('loadMessages error:', e);
  }
}

function renderMessages() {
  const box = $('messages');
  const ch = getActiveChatChannelObj();
  if (!ch || !state.activeConvKey) {
    box.innerHTML = '<div class="empty-state">请从左侧选择一个会话查看聊天记录。</div>';
    return;
  }
  const key = msgCacheKey(ch.name, state.activeConvKey);
  const msgs = state.messagesByKey[key] || [];
  if (!msgs.length) {
    const ui = getChannelUI(ch);
    box.innerHTML = ui.allow_web_input
      ? '<div class="empty-state">还没有聊天记录，发一句话试试吧。</div>'
      : '<div class="empty-state">该渠道此会话暂无消息记录。</div>';
    return;
  }

  box.innerHTML = msgs.map((m) => {
    const cls = m.is_self ? 'self' : 'user';
    const who = m.is_self ? state.agentName : (m.sender_name || m.sender_id);
    const ts = m.timestamp ? new Date(m.timestamp).toLocaleTimeString('zh-CN', { hour12: false }) : '';
    const chTag = m.channel ? `<span style="opacity:.7;">[${esc(normalizeChannel(m.channel))}]</span>` : '';
    const segHTML = (m.segments || []).map((seg) => {
      if (seg.type === 'text') return `<div>${esc(seg.text)}</div>`;
      if (seg.type === 'image' || seg.type === 'sticker') {
        const src = seg.url || seg.path || '';
        return src
          ? `<img src="${esc(src)}" alt="${esc(seg.type)}" data-lightbox-src="${esc(src)}">`
          : `<div>[${esc(seg.type)}]</div>`;
      }
      if (seg.type === 'video') return '<div>[收到一段视频]</div>';
      return `<div>${esc(seg.text || '[' + seg.type + ']')}</div>`;
    }).join('');

    return `
      <div class="msg-row ${cls}">
        <div class="msg-head"><strong>${esc(who)}</strong>${chTag}<span>${esc(ts)}</span></div>
        <div class="bubble">${segHTML}</div>
      </div>
    `;
  }).join('');

  box.querySelectorAll('[data-lightbox-src]').forEach((img) => {
    img.addEventListener('click', () => {
      $('lightboxImg').src = img.dataset.lightboxSrc;
      openModal('imageLightbox');
    });
  });

  box.scrollTop = box.scrollHeight;
}

function appendMessageLive(msg) {
  if (!msg || !msg.conv_key) return;
  const chName = normalizeChannel(msg.channel || 'webchat');
  const key = msgCacheKey(chName, msg.conv_key);
  if (!state.messagesByKey[key]) state.messagesByKey[key] = [];
  const list = state.messagesByKey[key];
  if (msg.id && list.some((x) => x.id === msg.id)) return;
  list.push(msg);

  const activeCh = normalizeChannel(state.activeChatChannel);
  if (msg.conv_key === state.activeConvKey && chName === activeCh) {
    renderMessages();
  }

  // If this conversation wasn't listed under this channel yet, refresh state quietly
  const conv = state.conversations.find((c) => c.conv_key === msg.conv_key);
  if (!conv || !getConversationChannels(conv).includes(chName)) {
    loadState(true).catch(() => {});
  }
}

function renderTraces() {
  const el = $('traceList');
  const traces = state.traces.filter((t) => !state.activeConvKey || t.conv_key === state.activeConvKey);
  $('traceCountPill').textContent = `${traces.length} 条`;
  $('thinkingBar').classList.toggle('show', !!traces.find((t) => t.status === 'thinking'));

  if (!traces.length) {
    el.innerHTML = '<div class="empty-state">当前会话暂无决策轨迹。收到消息后将实时展示思考过程。</div>';
    return;
  }

  const statusMap = {
    thinking: ['思考中', 'blue'],
    replied: ['已回复', 'ok'],
    ignored: ['潜水未回', 'warn'],
    interrupted: ['被打断', 'purple'],
    dropped: ['已过滤', 'warn'],
    error: ['出错', 'err'],
  };

  el.innerHTML = traces.slice(0, 15).map((t) => {
    const [stLabel, stCls] = statusMap[t.status] || [t.status || '未知', ''];
    const ts = t.timestamp ? new Date(t.timestamp).toLocaleTimeString('zh-CN', { hour12: false }) : '';

    const badges = [];
    if (t.channel) badges.push(`<span class="pill slate">${esc(normalizeChannel(t.channel))}</span>`);
    if (t.incoming_count > 1) badges.push(`<span class="pill ok">合并 ${t.incoming_count} 条</span>`);
    if (t.person) badges.push(`<span class="pill blue">人物: ${esc(t.person.name)}</span>`);
    if (t.stranger_created) badges.push(`<span class="pill purple">新陌生人建档</span>`);
    if (t.group) badges.push(`<span class="pill purple">群聊: ${esc(t.group.name)}</span>`);

    const hooksHTML = t.plugins_run
      ? Object.entries(t.plugins_run)
        .filter(([, arr]) => arr && arr.length)
        .map(([k, arr]) => `<span class="pill">${esc(k)}: ${esc(arr.join(', '))}</span>`)
        .join('')
      : '';

    let plannerHTML = '';
    if (t.planner_decision) {
      plannerHTML = `<div class="hint-text" style="font-weight:600;">决策层 (Planner)</div><div class="code-box">${esc(JSON.stringify(t.planner_decision, null, 2))}</div>`;
    } else if (t.planner_raw) {
      plannerHTML = `<div class="code-box">${esc(t.planner_raw)}</div>`;
    }

    let toolsHTML = '';
    if (t.tool_calls && t.tool_calls.length) {
      toolsHTML = t.tool_calls.map((tc) =>
        `<div class="note-box"><strong>工具 ${esc(tc.tool_name)}</strong>: ${esc(tc.output)}</div>`
      ).join('');
    }

    let repliesHTML = '';
    if (t.replies && t.replies.length) {
      repliesHTML = t.replies.map((r) => {
        const bList = (r.bubbles || []).map((b, idx) => `
          <div class="bubble-trace-item">
            <span class="mono" style="color:var(--purple);flex-shrink:0;">#${idx + 1} · ${b.delay_ms || 0}ms</span>
            <span style="flex:1;">${esc(b.text || '[多媒体]')}</span>
            <span class="pill ${idx < r.sent_count ? 'ok' : 'warn'}">${idx < r.sent_count ? '已发' : '取消'}</span>
          </div>
        `).join('');
        return `
          <div class="hint-text" style="font-weight:600;">回复层 (Replyer) → ${esc(r.target_conv)}</div>
          <div class="note-box">${esc(r.replyer_text)}</div>
          ${bList ? `<div style="display:flex;flex-direction:column;gap:4px;">${bList}</div>` : ''}
        `;
      }).join('');
    }

    const errHTML = t.error
      ? `<div class="alert-box danger">${esc(t.error)}</div>`
      : '';

    return `
      <div class="card" style="padding:12px 13px;gap:7px;">
        <div class="card-head">
          <div class="kv-row">
            <span class="pill ${stCls}">${esc(stLabel)}</span>
            <span class="hint-text">${esc(ts)}</span>
          </div>
          <span class="mono hint-text">${t.duration_ms ? t.duration_ms + 'ms' : '...'}</span>
        </div>
        <div class="hint-text" style="white-space:nowrap;overflow:hidden;text-overflow:ellipsis;">入站: ${esc(t.incoming_preview || '')}</div>
        ${badges.length ? `<div class="kv-row">${badges.join('')}</div>` : ''}
        ${hooksHTML ? `<div class="kv-row">${hooksHTML}</div>` : ''}
        ${plannerHTML}
        ${toolsHTML}
        ${repliesHTML}
        ${errHTML}
      </div>
    `;
  }).join('');
}

function upsertTrace(tr) {
  if (!tr) return;
  const idx = state.traces.findIndex((x) => x.id === tr.id);
  if (idx >= 0) state.traces[idx] = tr;
  else state.traces.unshift(tr);
  if (state.traces.length > 60) state.traces.length = 60;
  renderTraces();
}

async function sendMessage() {
  const ch = getActiveChatChannelObj();
  if (!ch || !getChannelUI(ch).allow_web_input) return;

  const text = $('msgInput').value.trim();
  const img = state.pendingImageDataURL;
  if (!text && !img) return;

  const conv = getActiveConv();
  if (!conv) return;

  let senderAccount = getBoundAccountHint(conv, ch.name) || conv.webchat_account || 'user_zhangsan';
  let senderName = conv.title;
  if (conv.kind === 'group') {
    const sel = $('speakerSelect');
    const opt = sel.selectedOptions[0];
    senderAccount = sel.value;
    senderName = opt ? (opt.dataset.name || '') : '';
    if (senderAccount === '__new_stranger__') {
      senderAccount = 'guest_' + Math.random().toString(16).slice(2, 8);
      senderName = '路人_' + senderAccount.slice(-4);
    }
  }

  $('msgInput').value = '';
  clearPendingImage();

  try {
    const res = await api('/api/send', {
      method: 'POST',
      body: JSON.stringify({
        channel: ch.name,
        conv_key: conv.conv_key,
        sender_account: senderAccount,
        sender_name: senderName,
        text,
        image_data_url: img,
      }),
    });
    if (res.stranger_created && res.person) {
      showToast(`已为未知账号自动建档: ${res.person.id}.md`);
      await loadState(true);
    }
  } catch (e) {
    showToast('发送失败: ' + e.message);
  }
}

function setPendingImage(dataURL) {
  state.pendingImageDataURL = dataURL;
  $('imgPreview').src = dataURL;
  $('imgPreviewWrap').classList.add('show');
}

function clearPendingImage() {
  state.pendingImageDataURL = '';
  $('imgPreview').src = '';
  $('imgPreviewWrap').classList.remove('show');
  $('imgInput').value = '';
}

function readImageFile(file) {
  const ch = getActiveChatChannelObj();
  if (!ch || !getChannelUI(ch).allow_image_upload) return;
  if (!file || !file.type.startsWith('image/')) return;
  const reader = new FileReader();
  reader.onload = () => setPendingImage(reader.result);
  reader.readAsDataURL(file);
}

// ============================================================
// MODULE 2B: Communicator -> Contacts (Master-Detail + Visual)
// ============================================================

function extractBindings(entity) {
  if (!entity) return [];
  if (Array.isArray(entity.bindings) && entity.bindings.length > 0) {
    return entity.bindings.map((b) => ({
      channel: normalizeChannel(b.channel),
      account: String(b.account || ''),
    }));
  }
  const out = [];
  const seen = new Set();
  for (const [k, v] of Object.entries(entity.accounts || {})) {
    const ch = normalizeChannel(k);
    const key = `${ch}:${v}`;
    if (v && !seen.has(key)) {
      seen.add(key);
      out.push({ channel: ch, account: String(v) });
    }
  }
  for (const [k, arr] of Object.entries(entity.extra_accounts || {})) {
    const ch = normalizeChannel(k);
    for (const v of (arr || [])) {
      const key = `${ch}:${v}`;
      if (v && !seen.has(key)) {
        seen.add(key);
        out.push({ channel: ch, account: String(v) });
      }
    }
  }
  return out;
}

function refreshSelectedContactDraft() {
  const { kind, id } = state.selectedContact;
  if (kind === 'person') {
    const p = state.people.find((x) => x.id === id);
    if (!p) {
      state.selectedContact = { kind: 'self', id: 'self' };
      state.contactDraft = null;
      return;
    }
    state.contactDraft = {
      id: p.id,
      name: p.name || '',
      relation: p.relation || '',
      aliases: Array.isArray(p.aliases) ? p.aliases.slice() : [],
      bindings: extractBindings(p),
      owner_notes: p.owner_notes || '',
      long_term_memory: p.long_term_memory || '',
      channel_memories: { ...(p.channel_memories || {}) },
      file_path: p.file_path || `data/people/${p.id}.md`,
    };
  } else if (kind === 'group') {
    const g = state.groups.find((x) => x.id === id);
    if (!g) {
      state.selectedContact = { kind: 'self', id: 'self' };
      state.contactDraft = null;
      return;
    }
    state.contactDraft = {
      id: g.id,
      name: g.name || '',
      bindings: extractBindings(g),
      owner_notes: g.owner_notes || '',
      group_memory: g.group_memory || '',
      file_path: g.file_path || `data/groups/${g.id}.md`,
    };
  } else {
    state.contactDraft = null;
  }
}

function selectContact(kind, id, mode) {
  state.selectedContact = { kind, id };
  state.contactDirty = false;
  if (kind === 'self') {
    state.contactViewMode = 'markdown';
  } else if (mode) {
    state.contactViewMode = mode;
  } else {
    state.contactViewMode = 'visual';
  }
  refreshSelectedContactDraft();
  renderContactsList();
  renderContactDetail();
  if (kind === 'self' || state.contactViewMode === 'markdown') {
    loadRawCard(kind, id);
  }
}

function matchesSearch(entity, kind, q) {
  if (!q) return true;
  const hay = [
    entity.id,
    entity.name,
    entity.relation || '',
    ...(entity.aliases || []),
    ...extractBindings(entity).map((b) => `${b.channel}:${b.account}`),
  ].join(' ').toLowerCase();
  return hay.includes(q);
}

function renderContactsList() {
  const q = state.contactSearch.trim().toLowerCase();
  const list = $('contactList');
  const people = state.people.filter((p) => matchesSearch(p, 'person', q));
  const groups = state.groups.filter((g) => matchesSearch(g, 'group', q));

  const isSelected = (k, id) => state.selectedContact.kind === k && state.selectedContact.id === id;

  let html = '';
  if (!q || 'self.md 毛毛 人设 自我设定'.includes(q)) {
    html += `
      <div class="list-group-label">自我设定</div>
      <div class="list-item ${isSelected('self', 'self') ? 'active' : ''}" data-c-kind="self" data-c-id="self">
        <div class="list-item-top">
          <span class="list-item-title">self.md · ${esc(state.agentName)}人设</span>
          <span class="pill blue">核心</span>
        </div>
        <div class="hint-text" style="font-size:11.5px;">自我设定 / 底线原则 / 近期日记</div>
      </div>
    `;
  }

  html += `<div class="list-group-label">人物通讯录 (${people.length})</div>`;
  if (!people.length) {
    html += `<div class="hint-text" style="padding:6px 10px;">无匹配人物</div>`;
  } else {
    html += people.map((p) => {
      const bindings = extractBindings(p);
      const uniqueChannels = [...new Set(bindings.map((b) => b.channel))];
      const aliasBadges = (p.aliases || []).slice(0, 3).map((a) => `<span class="pill">${esc(a)}</span>`).join('');
      const chBadges = uniqueChannels.map((ch) => `<span class="pill blue">${esc(ch)}</span>`).join('');
      return `
        <div class="list-item ${isSelected('person', p.id) ? 'active' : ''}" data-c-kind="person" data-c-id="${esc(p.id)}">
          <div class="list-item-top">
            <span class="list-item-title">${esc(p.name)}</span>
            ${p.relation ? `<span class="pill slate">${esc(p.relation)}</span>` : ''}
          </div>
          <div class="kv-row">${chBadges}${aliasBadges}</div>
        </div>
      `;
    }).join('');
  }

  html += `<div class="list-group-label">群聊通讯录 (${groups.length})</div>`;
  if (!groups.length) {
    html += `<div class="hint-text" style="padding:6px 10px;">无匹配群聊</div>`;
  } else {
    html += groups.map((g) => {
      const bindings = extractBindings(g);
      const uniqueChannels = [...new Set(bindings.map((b) => b.channel))];
      const chBadges = uniqueChannels.map((ch) => `<span class="pill purple">${esc(ch)}</span>`).join('');
      return `
        <div class="list-item ${isSelected('group', g.id) ? 'active' : ''}" data-c-kind="group" data-c-id="${esc(g.id)}">
          <div class="list-item-top">
            <span class="list-item-title">群 · ${esc(g.name)}</span>
            <span class="mono hint-text">${esc(g.id)}</span>
          </div>
          <div class="kv-row">${chBadges || '<span class="hint-text" style="font-size:11px;">未绑定渠道</span>'}</div>
        </div>
      `;
    }).join('');
  }

  list.innerHTML = html;
  list.querySelectorAll('[data-c-kind]').forEach((node) => {
    node.addEventListener('click', () => {
      selectContact(node.dataset.cKind, node.dataset.cId);
    });
  });
}

function renderContactDetail() {
  const { kind, id } = state.selectedContact;
  const toggleEl = $('contactModeToggle');
  const visualEl = $('contactVisualBody');
  const mdEl = $('contactMarkdownBody');

  if (kind === 'self') {
    $('contactDetailTitle').textContent = `self.md · ${state.agentName}自我设定`;
    $('contactDetailKindPill').textContent = '自我设定';
    $('contactDetailKindPill').className = 'pill blue';
    $('contactDetailPath').textContent = state.cardRawCache.path || `${state.dataDir}/self.md`;
    $('mdEditorHint').textContent = '编辑自我人设、聊天风格、底线原则与近期日记；保存后立即热生效。';
    toggleEl.style.display = 'none';
    visualEl.style.display = 'none';
    mdEl.style.display = 'flex';
    return;
  }

  const d = state.contactDraft;
  if (!d) return;

  $('contactDetailTitle').textContent = kind === 'group' ? `群 · ${d.name || d.id}` : (d.name || d.id);
  $('contactDetailKindPill').textContent = kind === 'group' ? '群聊档案' : '人物档案';
  $('contactDetailKindPill').className = kind === 'group' ? 'pill purple' : 'pill blue';
  $('contactDetailPath').textContent = d.file_path || '';

  toggleEl.style.display = 'inline-flex';
  toggleEl.querySelectorAll('[data-contact-mode]').forEach((btn) => {
    btn.classList.toggle('active', btn.dataset.contactMode === state.contactViewMode);
  });

  if (state.contactViewMode === 'markdown') {
    visualEl.style.display = 'none';
    mdEl.style.display = 'flex';
    $('mdEditorHint').textContent = '直接查看或编辑明文 Markdown 源码（YAML Frontmatter + 分层记忆区块），保存后原子写回磁盘。';
    return;
  }

  mdEl.style.display = 'none';
  visualEl.style.display = 'flex';

  if (kind === 'person') {
    renderPersonVisualEditor(d);
  } else {
    renderGroupVisualEditor(d);
  }
}

function formatScopeBadge(scope) {
  const parts = String(scope || '').split(':');
  const ch = parts[0] || 'unknown';
  if (parts[1] === 'group') {
    return `${ch} · 群聊 (${parts.slice(2).join(':') || 'group'})`;
  }
  if (parts[1] === 'dm') {
    return `${ch} · 私聊`;
  }
  return scope;
}

function renderPersonVisualEditor(d) {
  const aliasesHTML = (d.aliases || []).map((a, idx) => `
    <span class="tag-chip">
      <span>${esc(a)}</span>
      <button type="button" data-rm-alias="${idx}" title="移除外号">×</button>
    </span>
  `).join('');

  const presetsHTML = RELATION_PRESETS.map((rel) => `
    <button type="button" class="preset-chip ${d.relation === rel ? 'active' : ''}" data-rel-preset="${esc(rel)}">${esc(rel)}</button>
  `).join('');

  const bindingsHTML = (d.bindings || []).length
    ? d.bindings.map((b, idx) => `
        <div class="binding-row">
          <div class="kv-row">
            <span class="pill blue">${esc(b.channel)}</span>
            <span class="mono">${esc(b.account)}</span>
          </div>
          <button type="button" class="btn btn-xs btn-danger" data-rm-binding="${idx}">解绑</button>
        </div>
      `).join('')
    : '<div class="hint-text">尚未绑定任何平台账号，可下方添加绑定以关联跨端消息。</div>';

  const scopes = Object.keys(d.channel_memories || {}).sort();
  const chanMemHTML = scopes.length
    ? scopes.map((scope) => `
        <div class="channel-mem-card">
          <div class="card-head">
            <div class="kv-row">
              <span class="pill purple">${esc(formatScopeBadge(scope))}</span>
              <span class="mono hint-text">${esc(scope)}</span>
            </div>
            <button type="button" class="btn btn-xs btn-danger" data-del-scope="${esc(scope)}">删除该作用域</button>
          </div>
          <textarea data-scope-text="${esc(scope)}" placeholder="该渠道/会话作用域的独立近期记忆...">${esc(d.channel_memories[scope] || '')}</textarea>
        </div>
      `).join('')
    : '<div class="hint-text">暂无按渠道隔离的渠道记忆。在对应渠道聊天并做梦复盘后会自动沉淀，也可手动新增作用域。</div>';

  $('contactVisualBody').innerHTML = `
    <div class="detail-max">
      <!-- 1. Identity & Relation -->
      <div class="card">
        <div class="card-head">
          <span class="card-title">基础身份与关系</span>
          <span class="mono hint-text">id: ${esc(d.id)}</span>
        </div>

        <div class="field-row-2">
          <div class="field">
            <label for="pNameInput">名字 (name)</label>
            <input id="pNameInput" type="text" value="${esc(d.name)}" placeholder="人物名字">
            <div class="hint-text">首次从渠道自动获取，WebUI 与机器人均可修改</div>
          </div>
          <div class="field">
            <label for="pRelInput">关系 (relation)</label>
            <input id="pRelInput" type="text" value="${esc(d.relation)}" placeholder="例如: 朋友 / 大学室友">
            <div class="chip-list" style="margin-top:3px;">${presetsHTML}</div>
          </div>
        </div>

        <div class="field">
          <label>外号 / 昵称 (aliases)</label>
          <div class="chip-list" id="pAliasChips">${aliasesHTML || '<span class="hint-text">暂无外号</span>'}</div>
          <div class="inline-add-row" style="margin-top:6px;">
            <input id="pAliasNewInput" type="text" placeholder="输入新外号后按 Enter 或点击添加..." style="flex:1;">
            <button type="button" class="btn btn-sm" id="btnAddAlias">+ 添加外号</button>
          </div>
          <div class="hint-text">也可由做梦模式或聊天过程中的工具自动总结补充</div>
        </div>
      </div>

      <!-- 2. Channel Account Bindings -->
      <div class="card">
        <div class="card-head">
          <span class="card-title">渠道账号绑定 (bindings)</span>
          <span class="pill blue">${(d.bindings || []).length} 个绑定</span>
        </div>
        <div class="binding-list">${bindingsHTML}</div>
        <div class="inline-add-row" style="padding-top:6px;border-top:1px dashed var(--border);">
          <select id="pBindChSelect" style="width:130px;">
            <option value="webchat">webchat</option>
            <option value="qq">qq</option>
            <option value="__custom__">自定义渠道...</option>
          </select>
          <input id="pBindChCustom" type="text" placeholder="渠道名" style="width:120px;display:none;">
          <input id="pBindAccInput" type="text" placeholder="平台账号 ID（如 QQ openid 或 user_xxx）" style="flex:1;">
          <button type="button" class="btn btn-sm" id="btnAddBinding">添加绑定</button>
        </div>
      </div>

      <!-- 3. Owner Notes (Human Only) -->
      <div class="card">
        <div class="card-head">
          <span class="card-title">统筹者备注（人工只读区）</span>
          <span class="pill warn">仅人工可编辑 · AI 严禁修改</span>
        </div>
        <div class="field">
          <textarea id="pOwnerNotesInput" rows="3" placeholder="写给毛毛的最高优先级人物说明与注意事项...">${esc(d.owner_notes)}</textarea>
        </div>
      </div>

      <!-- 4. Tiered Memory -->
      <div class="card">
        <div class="card-head">
          <span class="card-title">分层记忆（总体记忆 + 渠道记忆）</span>
          <span class="pill purple">AI 思考时可见全部记忆</span>
        </div>
        <div class="alert-box blue">
          机器人思考时可看到全部「总体记忆」与「渠道记忆」，同时能区分不同渠道与群聊的对话语境，避免串台。人工也可以直接微调。
        </div>

        <div class="field">
          <label for="pLongMemInput">
            <span>总体记忆 (long_term_memory)</span>
            <span class="hint-text">跨渠道的个人基本信息、性格、长期喜好</span>
          </label>
          <textarea id="pLongMemInput" rows="5" placeholder="- 性格、职业、喜好等跨平台通用长期记忆...">${esc(d.long_term_memory)}</textarea>
        </div>

        <div style="border-top:1px solid var(--border);padding-top:12px;display:flex;flex-direction:column;gap:10px;">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;">
            <span style="font-weight:700;font-size:13.5px;">渠道记忆 (channel_memories)</span>
            <div class="inline-add-row">
              <input id="pNewScopeInput" type="text" placeholder="如 webchat:dm 或 qq:group:dorm_404" style="width:230px;padding:5px 9px;font-size:12px;">
              <button type="button" class="btn btn-xs" id="btnAddScope">+ 新增作用域</button>
            </div>
          </div>
          <div class="channel-mem-grid">${chanMemHTML}</div>
        </div>
      </div>

      <!-- 5. Bottom Action Bar -->
      <div class="action-bar">
        <div style="display:flex;gap:8px;flex-wrap:wrap;">
          <button type="button" class="btn btn-primary" id="btnSavePerson">保存修改</button>
          <button type="button" class="btn" id="btnOpenMergePerson">合并其他通讯录位</button>
        </div>
        <button type="button" class="btn btn-danger" id="btnDeletePerson">删除人物</button>
      </div>
    </div>
  `;

  // Bind Person visual events
  const markDirty = () => { state.contactDirty = true; };
  $('pNameInput').addEventListener('input', (e) => { d.name = e.target.value; markDirty(); });
  $('pRelInput').addEventListener('input', (e) => { d.relation = e.target.value; markDirty(); });
  $('pOwnerNotesInput').addEventListener('input', (e) => { d.owner_notes = e.target.value; markDirty(); });
  $('pLongMemInput').addEventListener('input', (e) => { d.long_term_memory = e.target.value; markDirty(); });

  $('contactVisualBody').querySelectorAll('[data-rel-preset]').forEach((btn) => {
    btn.addEventListener('click', () => {
      d.relation = btn.dataset.relPreset;
      markDirty();
      renderPersonVisualEditor(d);
    });
  });

  const addAlias = () => {
    const val = $('pAliasNewInput').value.trim();
    if (!val) return;
    if (!d.aliases.includes(val)) {
      d.aliases.push(val);
      markDirty();
      renderPersonVisualEditor(d);
    } else {
      $('pAliasNewInput').value = '';
    }
  };
  $('btnAddAlias').addEventListener('click', addAlias);
  $('pAliasNewInput').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') { e.preventDefault(); addAlias(); }
  });
  $('contactVisualBody').querySelectorAll('[data-rm-alias]').forEach((btn) => {
    btn.addEventListener('click', () => {
      d.aliases.splice(parseInt(btn.dataset.rmAlias, 10), 1);
      markDirty();
      renderPersonVisualEditor(d);
    });
  });

  $('pBindChSelect').addEventListener('change', (e) => {
    $('pBindChCustom').style.display = e.target.value === '__custom__' ? '' : 'none';
  });
  $('btnAddBinding').addEventListener('click', () => {
    let ch = $('pBindChSelect').value;
    if (ch === '__custom__') ch = $('pBindChCustom').value.trim();
    ch = normalizeChannel(ch);
    const acc = $('pBindAccInput').value.trim();
    if (!ch || !acc) {
      showToast('请填写渠道名与账号 ID');
      return;
    }
    if (!d.bindings.some((b) => b.channel === ch && b.account === acc)) {
      d.bindings.push({ channel: ch, account: acc });
      markDirty();
      renderPersonVisualEditor(d);
    }
  });
  $('contactVisualBody').querySelectorAll('[data-rm-binding]').forEach((btn) => {
    btn.addEventListener('click', () => {
      d.bindings.splice(parseInt(btn.dataset.rmBinding, 10), 1);
      markDirty();
      renderPersonVisualEditor(d);
    });
  });

  $('contactVisualBody').querySelectorAll('[data-scope-text]').forEach((ta) => {
    ta.addEventListener('input', () => {
      d.channel_memories[ta.dataset.scopeText] = ta.value;
      markDirty();
    });
  });
  $('contactVisualBody').querySelectorAll('[data-del-scope]').forEach((btn) => {
    btn.addEventListener('click', () => {
      delete d.channel_memories[btn.dataset.delScope];
      markDirty();
      renderPersonVisualEditor(d);
    });
  });
  $('btnAddScope').addEventListener('click', () => {
    const scope = $('pNewScopeInput').value.trim();
    if (!scope) return;
    if (!(scope in d.channel_memories)) {
      d.channel_memories[scope] = '';
      markDirty();
      renderPersonVisualEditor(d);
    }
  });

  $('btnSavePerson').addEventListener('click', savePersonVisual);
  $('btnOpenMergePerson').addEventListener('click', openMergePersonModal);
  $('btnDeletePerson').addEventListener('click', deleteCurrentPerson);
}

function renderGroupVisualEditor(d) {
  const bindingsHTML = (d.bindings || []).length
    ? d.bindings.map((b, idx) => `
        <div class="binding-row">
          <div class="kv-row">
            <span class="pill purple">${esc(b.channel)}</span>
            <span class="mono">${esc(b.account)}</span>
          </div>
          <button type="button" class="btn btn-xs btn-danger" data-g-rm-binding="${idx}">解绑</button>
        </div>
      `).join('')
    : '<div class="hint-text">尚未绑定任何平台群 ID。</div>';

  $('contactVisualBody').innerHTML = `
    <div class="detail-max">
      <div class="card">
        <div class="card-head">
          <span class="card-title">群聊基础信息</span>
          <span class="mono hint-text">id: ${esc(d.id)}</span>
        </div>
        <div class="field">
          <label for="gNameInput">群名 (name)</label>
          <input id="gNameInput" type="text" value="${esc(d.name)}" placeholder="群聊名称">
        </div>
      </div>

      <div class="card">
        <div class="card-head">
          <span class="card-title">渠道群号绑定 (bindings)</span>
          <span class="pill purple">${(d.bindings || []).length} 个绑定</span>
        </div>
        <div class="binding-list">${bindingsHTML}</div>
        <div class="inline-add-row" style="padding-top:6px;border-top:1px dashed var(--border);">
          <select id="gBindChSelect" style="width:130px;">
            <option value="webchat">webchat</option>
            <option value="qq">qq</option>
            <option value="__custom__">自定义渠道...</option>
          </select>
          <input id="gBindChCustom" type="text" placeholder="渠道名" style="width:120px;display:none;">
          <input id="gBindAccInput" type="text" placeholder="平台群 ID（如 QQ group_openid）" style="flex:1;">
          <button type="button" class="btn btn-sm" id="btnAddGroupBinding">添加绑定</button>
        </div>
      </div>

      <div class="card">
        <div class="card-head">
          <span class="card-title">群规与统筹者备注 (owner_notes)</span>
          <span class="pill warn">仅人工可编辑 · AI 严禁修改</span>
        </div>
        <div class="field">
          <textarea id="gOwnerNotesInput" rows="3" placeholder="群聊规则、隐私边界、发言频率注意事项...">${esc(d.owner_notes)}</textarea>
        </div>
      </div>

      <div class="card">
        <div class="card-head">
          <span class="card-title">群记忆与共同梗 (group_memory)</span>
          <span class="pill purple">AI 做梦层自动维护</span>
        </div>
        <div class="field">
          <textarea id="gMemoryInput" rows="6" placeholder="- 群聊氛围、共同梗、成员互动习惯...">${esc(d.group_memory)}</textarea>
        </div>
      </div>

      <div class="action-bar">
        <button type="button" class="btn btn-primary" id="btnSaveGroup">保存修改</button>
        <button type="button" class="btn btn-danger" id="btnDeleteGroup">删除群聊</button>
      </div>
    </div>
  `;

  const markDirty = () => { state.contactDirty = true; };
  $('gNameInput').addEventListener('input', (e) => { d.name = e.target.value; markDirty(); });
  $('gOwnerNotesInput').addEventListener('input', (e) => { d.owner_notes = e.target.value; markDirty(); });
  $('gMemoryInput').addEventListener('input', (e) => { d.group_memory = e.target.value; markDirty(); });

  $('gBindChSelect').addEventListener('change', (e) => {
    $('gBindChCustom').style.display = e.target.value === '__custom__' ? '' : 'none';
  });
  $('btnAddGroupBinding').addEventListener('click', () => {
    let ch = $('gBindChSelect').value;
    if (ch === '__custom__') ch = $('gBindChCustom').value.trim();
    ch = normalizeChannel(ch);
    const acc = $('gBindAccInput').value.trim();
    if (!ch || !acc) {
      showToast('请填写渠道名与群 ID');
      return;
    }
    if (!d.bindings.some((b) => b.channel === ch && b.account === acc)) {
      d.bindings.push({ channel: ch, account: acc });
      markDirty();
      renderGroupVisualEditor(d);
    }
  });
  $('contactVisualBody').querySelectorAll('[data-g-rm-binding]').forEach((btn) => {
    btn.addEventListener('click', () => {
      d.bindings.splice(parseInt(btn.dataset.gRmBinding, 10), 1);
      markDirty();
      renderGroupVisualEditor(d);
    });
  });

  $('btnSaveGroup').addEventListener('click', saveGroupVisual);
  $('btnDeleteGroup').addEventListener('click', deleteCurrentGroup);
}

async function savePersonVisual() {
  const d = state.contactDraft;
  if (!d) return;
  try {
    await api('/api/contacts/people', {
      method: 'PUT',
      body: JSON.stringify({
        id: d.id,
        name: d.name.trim(),
        relation: d.relation.trim(),
        aliases: d.aliases,
        bindings: d.bindings,
        owner_notes: d.owner_notes,
        long_term_memory: d.long_term_memory,
        channel_memories: d.channel_memories,
        replace_channel_memories: true,
      }),
    });
    state.contactDirty = false;
    showToast(`人物档案 ${d.name || d.id} 已保存并热生效`);
    await loadState(true);
  } catch (e) {
    showToast('保存人物失败: ' + e.message);
  }
}

async function saveGroupVisual() {
  const d = state.contactDraft;
  if (!d) return;
  try {
    await api('/api/contacts/groups', {
      method: 'PUT',
      body: JSON.stringify({
        id: d.id,
        name: d.name.trim(),
        bindings: d.bindings,
        owner_notes: d.owner_notes,
        group_memory: d.group_memory,
      }),
    });
    state.contactDirty = false;
    showToast(`群聊档案 ${d.name || d.id} 已保存并热生效`);
    await loadState(true);
  } catch (e) {
    showToast('保存群聊失败: ' + e.message);
  }
}

async function deleteCurrentPerson() {
  const d = state.contactDraft;
  if (!d) return;
  if (!window.confirm(`确认永久删除人物档案「${d.name || d.id} (${d.id}.md)」吗？此操作不可撤销。`)) return;
  try {
    await api('/api/contacts/people?id=' + encodeURIComponent(d.id), { method: 'DELETE' });
    state.contactDirty = false;
    state.selectedContact = { kind: 'self', id: 'self' };
    showToast(`已删除人物档案 ${d.id}`);
    await loadState(true);
  } catch (e) {
    showToast('删除失败: ' + e.message);
  }
}

async function deleteCurrentGroup() {
  const d = state.contactDraft;
  if (!d) return;
  if (!window.confirm(`确认永久删除群聊档案「${d.name || d.id} (${d.id}.md)」吗？此操作不可撤销。`)) return;
  try {
    await api('/api/contacts/groups?id=' + encodeURIComponent(d.id), { method: 'DELETE' });
    state.contactDirty = false;
    state.selectedContact = { kind: 'self', id: 'self' };
    showToast(`已删除群聊档案 ${d.id}`);
    await loadState(true);
  } catch (e) {
    showToast('删除失败: ' + e.message);
  }
}

function openMergePersonModal() {
  const d = state.contactDraft;
  if (!d || state.selectedContact.kind !== 'person') return;
  const others = state.people.filter((p) => p.id !== d.id);
  if (!others.length) {
    showToast('当前没有其他人物档案可供合并');
    return;
  }
  $('mergeTargetLabel').textContent = `${d.name || d.id} (${d.id}.md)`;
  $('mergeSourceSelect').innerHTML = others.map((p) => {
    const chs = [...new Set(extractBindings(p).map((b) => b.channel))].join(', ');
    return `<option value="${esc(p.id)}">${esc(p.name)} (${esc(p.id)})${chs ? ' · ' + esc(chs) : ''}</option>`;
  }).join('');
  openModal('mergePersonModal');
}

async function submitMergePerson(e) {
  e.preventDefault();
  const targetId = state.selectedContact.id;
  const sourceId = $('mergeSourceSelect').value;
  if (!targetId || !sourceId || targetId === sourceId) return;
  try {
    await api('/api/contacts/people/merge', {
      method: 'POST',
      body: JSON.stringify({ target_id: targetId, source_id: sourceId }),
    });
    closeModal('mergePersonModal');
    state.contactDirty = false;
    showToast(`已完成永久合并：${sourceId} → ${targetId}`);
    await loadState(true);
    selectContact('person', targetId, 'visual');
  } catch (err) {
    showToast('合并失败: ' + err.message);
  }
}

async function loadRawCard(kind, id) {
  try {
    const data = await api(`/api/cards?kind=${encodeURIComponent(kind)}&id=${encodeURIComponent(id)}`);
    state.cardRawCache = { path: data.path || '', content: data.content || '' };
    $('contactDetailPath').textContent = data.path || $('contactDetailPath').textContent;
    $('cardEditor').value = data.content || '';
  } catch (e) {
    showToast('读取名片源码失败: ' + e.message);
  }
}

async function saveRawCard() {
  const { kind, id } = state.selectedContact;
  try {
    await api('/api/cards', {
      method: 'PUT',
      body: JSON.stringify({
        kind,
        id,
        content: $('cardEditor').value,
      }),
    });
    state.contactDirty = false;
    showToast('明文 Markdown 已保存并热生效');
    await loadState(true);
  } catch (e) {
    showToast('保存失败: ' + e.message);
  }
}

// ============================================================
// MODULE 3: Plugins Center (List + Dedicated Detail Subpage)
// ============================================================

function renderPluginsList() {
  const filter = state.pluginFilter;
  const list = state.plugins.filter((p) => filter === 'all' || p.kind === filter);
  const el = $('pluginCards');

  if (!list.length) {
    el.innerHTML = `<div class="card card-dashed"><div class="empty-state">当前筛选条件下暂无插件。</div></div>`;
    return;
  }

  el.innerHTML = list.map((p) => {
    const isBuiltin = p.kind === 'builtin';
    const stCls = p.status === 'running' ? 'ok' : (p.status === 'disabled' ? '' : 'warn');
    const hooksHTML = (p.hooks || []).map((h) => `<span class="pill blue">${esc(h)}</span>`).join('');
    const toolsHTML = (p.tools || []).map((t) => `<span class="pill purple">tool: ${esc(t.name)}</span>`).join('');
    return `
      <div class="card card-interactive" data-open-plugin="${esc(p.name)}">
        <div class="card-head">
          <div class="card-title">
            <span>${esc(p.name)}</span>
            ${p.version ? `<span class="mono hint-text">v${esc(p.version)}</span>` : ''}
          </div>
          <div class="kv-row">
            <span class="pill ${isBuiltin ? 'blue' : 'purple'}">${isBuiltin ? '内置' : '外部子进程'}</span>
            <span class="pill ${stCls}">${esc(p.status)}</span>
          </div>
        </div>
        <div class="hint-text" style="min-height:36px;">${esc(p.description || '无描述')}</div>
        <div class="kv-row">${hooksHTML}${toolsHTML}</div>
        <div class="card-footer">
          <label class="switch" data-stop-nav="1">
            <input type="checkbox" data-quick-toggle-plugin="${esc(p.name)}" data-plugin-kind="${esc(p.kind)}" ${p.enabled ? 'checked' : ''}>
            <span>${p.enabled ? '已启用' : '已停用'}</span>
          </label>
          <button type="button" class="btn btn-sm" data-open-plugin-btn="${esc(p.name)}">设置与详情 →</button>
        </div>
      </div>
    `;
  }).join('');

  el.querySelectorAll('[data-stop-nav]').forEach((node) => {
    node.addEventListener('click', (e) => e.stopPropagation());
  });
  el.querySelectorAll('[data-quick-toggle-plugin]').forEach((cb) => {
    cb.addEventListener('change', async (e) => {
      e.stopPropagation();
      await togglePluginEnabled(cb.dataset.quickTogglePlugin, cb.dataset.pluginKind, cb.checked);
    });
  });
  el.querySelectorAll('[data-open-plugin]').forEach((card) => {
    card.addEventListener('click', () => openPluginDetail(card.dataset.openPlugin, true));
  });
  el.querySelectorAll('[data-open-plugin-btn]').forEach((btn) => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      openPluginDetail(btn.dataset.openPluginBtn, true);
    });
  });
}

async function togglePluginEnabled(name, kind, enabled) {
  try {
    if (kind === 'builtin') {
      const res = await api('/api/plugins/builtin', {
        method: 'POST',
        body: JSON.stringify({ name, enabled }),
      });
      if (res.plugins) state.plugins = res.plugins;
      if (res.builtin_config) state.builtinPluginConfig = res.builtin_config;
    } else {
      const res = await api('/api/plugins/external/toggle', {
        method: 'POST',
        body: JSON.stringify({ name, enabled }),
      });
      if (res.plugins) state.plugins = res.plugins;
    }
    showToast(`插件 ${name} 已${enabled ? '启用' : '停用'}`);
    await loadState(true);
  } catch (e) {
    showToast('切换插件状态失败: ' + e.message);
    await loadState(true);
  }
}

async function openPluginDetail(name, updateRoute = true) {
  state.activePluginDetail = name;
  state.externalManifest = null;
  if (updateRoute) {
    state.activeView = 'plugins';
    applyActiveViewDOM();
    return;
  }

  const p = state.plugins.find((x) => x.name === name);
  renderPluginDetail(true);
  if (p && p.kind === 'external') {
    await fetchExternalManifest(name);
  }
}

async function fetchExternalManifest(name) {
  try {
    const data = await api('/api/plugins/external/config?name=' + encodeURIComponent(name));
    state.externalManifest = (data && data.manifest) ? data.manifest : data;
    if (state.activePluginDetail === name) {
      renderPluginDetail(false);
    }
  } catch (e) {
    showToast('读取外部插件配置失败: ' + e.message);
  }
}

function renderDreamTimelineHTML() {
  if (!state.dreamLogs.length) {
    return '<div class="hint-text">暂无梦境复盘记录。聊几句后点击「立即做梦」或等待会话空闲自动触发。</div>';
  }
  return state.dreamLogs.map((d) => {
    const ts = d.timestamp ? new Date(d.timestamp).toLocaleTimeString('zh-CN', { hour12: false }) : '';
    const cls = d.error ? 'err' : (d.skipped ? 'warn' : 'ok');
    const txt = d.error ? '失败' : (d.skipped ? '跳过' : '已更新记忆');
    const files = (d.updated_files || []).map((f) => `<div class="mono hint-text">• ${esc(f)}</div>`).join('');
    return `
      <div class="card" style="padding:11px 13px;gap:6px;box-shadow:none;background:var(--panel-alt);">
        <div class="card-head">
          <div class="kv-row">
            <span class="pill ${cls}">${esc(txt)}</span>
            <span class="pill purple">${esc(d.reason || 'nap')}</span>
            <span class="mono">${esc(d.conv_key || '-')}</span>
          </div>
          <span class="hint-text">${esc(ts)}</span>
        </div>
        <div class="note-box" style="background:#fff;">${esc(d.summary || d.skip_reason || d.error || '')}</div>
        ${files}
      </div>
    `;
  }).join('');
}

function renderPluginDetail(isInitial) {
  const name = state.activePluginDetail;
  const p = state.plugins.find((x) => x.name === name);
  const container = $('pluginDetailContent');

  if (!p) {
    $('pluginDetailName').textContent = name || '未知插件';
    $('pluginDetailVersion').textContent = '';
    $('pluginDetailKindPill').textContent = '';
    $('pluginDetailStatusPill').textContent = '';
    $('pluginDetailHeaderActions').innerHTML = '';
    container.innerHTML = `<div class="card"><div class="empty-state">未找到插件 <code>${esc(name)}</code>。</div></div>`;
    return;
  }

  const isBuiltin = p.kind === 'builtin';
  const stCls = p.status === 'running' ? 'ok' : (p.status === 'disabled' ? '' : 'warn');

  $('pluginDetailName').textContent = p.name;
  $('pluginDetailVersion').textContent = p.version ? `v${p.version}` : '';
  $('pluginDetailKindPill').textContent = isBuiltin ? '内置插件' : '外部子进程插件';
  $('pluginDetailKindPill').className = `pill ${isBuiltin ? 'blue' : 'purple'}`;
  $('pluginDetailStatusPill').textContent = p.status;
  $('pluginDetailStatusPill').className = `pill ${stCls}`;

  $('pluginDetailHeaderActions').innerHTML = `
    <label class="switch">
      <input type="checkbox" id="pluginMasterToggle" ${p.enabled ? 'checked' : ''}>
      <span>${p.enabled ? '已启用' : '已停用'}</span>
    </label>
  `;
  $('pluginMasterToggle').addEventListener('change', (e) => {
    togglePluginEnabled(p.name, p.kind, e.target.checked);
  });

  // Meta Info Card
  const hooksHTML = (p.hooks || []).length
    ? p.hooks.map((h) => `<span class="pill blue">${esc(h)}</span>`).join('')
    : '<span class="hint-text">无注册钩子</span>';

  const toolsHTML = (p.tools || []).length
    ? p.tools.map((t) => `
        <div class="tool-spec-item">
          <div class="kv-row">
            <span class="pill purple">${esc(t.name)}</span>
            <span class="hint-text">${esc(t.description || '')}</span>
          </div>
          ${t.parameters ? `<div class="code-box">${esc(JSON.stringify(t.parameters, null, 2))}</div>` : ''}
        </div>
      `).join('')
    : '<div class="hint-text">该插件未暴露额外工具。</div>';

  const extMetaHTML = !isBuiltin ? `
    <div style="border-top:1px solid var(--border);padding-top:10px;display:flex;flex-direction:column;gap:6px;">
      <div class="env-row"><span>插件目录</span><span class="mono">${esc(p.dir || '-')}</span></div>
      <div class="env-row"><span>启动命令</span><span class="mono">${esc((p.command || []).join(' ') || '-')}</span></div>
      <div class="env-row"><span>RPC 超时</span><span class="mono">${p.timeout_sec || 10}s</span></div>
      <div class="env-row"><span>累计重启次数</span><span class="mono">${p.restarts || 0}</span></div>
    </div>
  ` : '';

  const metaCardHTML = `
    <div class="card">
      <div class="card-head">
        <span class="card-title">插件元信息</span>
        <span class="mono hint-text">${esc(p.kind)}</span>
      </div>
      <div style="color:var(--text-secondary);font-size:13.5px;">${esc(p.description || '无描述')}</div>
      <div class="field">
        <label>挂载插槽 (Hooks)</label>
        <div class="kv-row">${hooksHTML}</div>
      </div>
      <div class="field">
        <label>暴露工具 (Tools)</label>
        <div style="display:flex;flex-direction:column;gap:8px;">${toolsHTML}</div>
      </div>
      ${extMetaHTML}
    </div>
  `;

  // Dedicated Settings Panel
  let settingsHTML = '';
  const cfg = p.config || {};

  if (p.name === 'debounce') {
    const waitMs = cfg.wait_ms ?? (state.builtinPluginConfig?.debounce?.wait_ms ?? 4500);
    settingsHTML = `
      <form class="card" id="formPluginDebounce">
        <div class="card-head">
          <span class="card-title">防抖与打断参数</span>
          <span class="pill blue">on_inbound</span>
        </div>
        <div class="alert-box blue">
          当用户连续发送多条短消息时，防抖插件会在等待窗口内将其扣留合并为单次思考批次；如果回复气泡尚未发送完毕又有新消息进入，会自动打断剩余气泡并重新规划回复。
        </div>
        <div class="field">
          <label for="pdWaitMs">防抖等待时长 (wait_ms，毫秒)</label>
          <input id="pdWaitMs" type="number" min="0" max="30000" step="100" value="${waitMs}">
          <div class="hint-text">设为 0 表示不等待直接放行；推荐范围 2500 ~ 6000 ms。</div>
        </div>
        <div>
          <button type="submit" class="btn btn-primary">保存并热生效</button>
        </div>
      </form>
    `;
  } else if (p.name === 'memory_inject') {
    const recent = cfg.recent_messages ?? (state.builtinPluginConfig?.memory_inject?.recent_messages ?? 20);
    settingsHTML = `
      <form class="card" id="formPluginMemInject">
        <div class="card-head">
          <span class="card-title">记忆注入与身份工具</span>
          <span class="pill blue">before_think</span>
        </div>
        <div class="alert-box blue">
          思考前自动向三层大脑注入「自我设定 + 人物总体记忆 + 按渠道隔离的渠道记忆 + 最近上下文」，并提供 <code>update_person_profile</code> 工具允许机器人在对话中自主更新对方的名字或外号。
        </div>
        <div class="field">
          <label for="pdMemRecent">注入最近对话条数 (recent_messages)</label>
          <input id="pdMemRecent" type="number" min="1" max="100" value="${recent}">
          <div class="hint-text">单次思考携带的最近聊天窗口条数，越大上下文越完整，Token 消耗也略增。</div>
        </div>
        <div>
          <button type="submit" class="btn btn-primary">保存并热生效</button>
        </div>
      </form>
    `;
  } else if (p.name === 'human_split') {
    const minD = cfg.min_delay_ms ?? (state.builtinPluginConfig?.human_split?.min_delay_ms ?? 400);
    const maxD = cfg.max_delay_ms ?? (state.builtinPluginConfig?.human_split?.max_delay_ms ?? 1500);
    settingsHTML = `
      <form class="card" id="formPluginHumanSplit">
        <div class="card-head">
          <span class="card-title">拟人化分段停顿参数</span>
          <span class="pill blue">before_send</span>
        </div>
        <div class="alert-box blue">
          将回复层生成的长文本按自然语义拆分为多条短气泡，并在气泡之间插入随机打字停顿，还原真人聊天节奏。
        </div>
        <div class="field-row-2">
          <div class="field">
            <label for="pdSplitMin">最小停顿 (min_delay_ms)</label>
            <input id="pdSplitMin" type="number" min="0" max="5000" step="50" value="${minD}">
          </div>
          <div class="field">
            <label for="pdSplitMax">最大停顿 (max_delay_ms)</label>
            <input id="pdSplitMax" type="number" min="0" max="10000" step="50" value="${maxD}">
          </div>
        </div>
        <div>
          <button type="submit" class="btn btn-primary">保存并热生效</button>
        </div>
      </form>
    `;
  } else if (p.name === 'dream_memory') {
    const dCfg = state.dreamSettings || { idle_minutes: 5, min_new_messages: 3, deep_dream_cron: '0 4 * * *' };
    const convOpts = state.conversations.map((c) =>
      `<option value="${esc(c.conv_key)}">${esc(c.title)} (${esc(c.conv_key)})</option>`
    ).join('');
    settingsHTML = `
      <div style="display:flex;flex-direction:column;gap:16px;">
        <form class="card" id="formPluginDreamConfig">
          <div class="card-head">
            <span class="card-title">做梦参数设置</span>
            <span class="pill purple">长记忆层 · on_idle</span>
          </div>
          <div class="field-row-2">
            <div class="field">
              <label for="pdDreamIdle">空闲触发分钟数 (idle_minutes)</label>
              <input id="pdDreamIdle" type="number" min="1" max="1440" value="${dCfg.idle_minutes ?? 5}" required>
            </div>
            <div class="field">
              <label for="pdDreamMinMsgs">最少新增消息数 (min_new_messages)</label>
              <input id="pdDreamMinMsgs" type="number" min="1" max="200" value="${dCfg.min_new_messages ?? 3}" required>
            </div>
          </div>
          <div class="field">
            <label for="pdDreamCron">每日深度做梦 Cron (deep_dream_cron，如 0 4 * * *)</label>
            <input id="pdDreamCron" type="text" value="${esc(dCfg.deep_dream_cron || '')}" placeholder="留空关闭定时深度复盘">
          </div>
          <div>
            <button type="submit" class="btn btn-purple">保存做梦参数</button>
          </div>
        </form>

        <div class="card">
          <div class="card-head">
            <span class="card-title">手动触发做梦复盘</span>
            <span class="pill blue">忽略最少条数门槛</span>
          </div>
          <div class="field">
            <label for="pdDreamConvSelect">选择复盘会话</label>
            <select id="pdDreamConvSelect">${convOpts || '<option value="">暂无会话</option>'}</select>
          </div>
          <div>
            <button type="button" class="btn btn-purple" id="btnPluginDreamNow">立即做梦 (Dream Now)</button>
          </div>
        </div>

        <div class="card">
          <div class="card-head">
            <span class="card-title">梦境复盘时间线</span>
            <span class="pill">${state.dreamLogs.length} 条记录</span>
          </div>
          <div class="dream-timeline" id="pluginDreamTimeline">${renderDreamTimelineHTML()}</div>
        </div>
      </div>
    `;
  } else if (!isBuiltin) {
    const m = state.externalManifest;
    const mode = state.externalConfigMode;
    const cfgJson = m ? JSON.stringify(m.config || {}, null, 2) : '{}';
    const rawYaml = m ? (m.raw_yaml || '') : '';
    const timeoutSec = m ? (m.timeout_sec || p.timeout_sec || 10) : (p.timeout_sec || 10);

    settingsHTML = `
      <div style="display:flex;flex-direction:column;gap:16px;">
        <div class="card">
          <div class="card-head">
            <span class="card-title">子进程生命周期控制</span>
            <span class="mono hint-text">${esc(m ? m.path : (p.dir || ''))}</span>
          </div>
          <div style="display:flex;gap:12px;flex-wrap:wrap;align-items:center;">
            <label class="switch">
              <input type="checkbox" id="extLifecycleToggle" ${p.enabled ? 'checked' : ''}>
              <span>${p.enabled ? '运行启用' : '已停用'}</span>
            </label>
            <button type="button" class="btn btn-primary btn-sm" id="btnExtRestart">重启子进程</button>
            <button type="button" class="btn btn-sm" id="btnExtRefresh">刷新配置</button>
          </div>
        </div>

        <div class="card">
          <div class="card-head">
            <span class="card-title">外部插件配置编辑器</span>
            <div class="segmented">
              <button type="button" class="seg-btn ${mode === 'form' ? 'active' : ''}" data-ext-mode="form">参数表单</button>
              <button type="button" class="seg-btn ${mode === 'yaml' ? 'active' : ''}" data-ext-mode="yaml">plugin.yaml 源码</button>
            </div>
          </div>

          ${!m ? '<div class="hint-text">正在读取 plugin.yaml 配置...</div>' : (
            mode === 'form'
              ? `
                <form id="formExtConfigForm" style="display:flex;flex-direction:column;gap:12px;">
                  <div class="field">
                    <label for="extTimeoutSec">RPC 请求超时 (timeout_sec，秒)</label>
                    <input id="extTimeoutSec" type="number" min="1" max="300" value="${timeoutSec}">
                  </div>
                  <div class="field">
                    <label for="extConfigJSON">插件配置参数 (manifest.config · JSON 对象)</label>
                    <textarea id="extConfigJSON" class="mono" rows="10" spellcheck="false">${esc(cfgJson)}</textarea>
                  </div>
                  <label class="check-row">
                    <input type="checkbox" id="extRestartAfterSave" checked>
                    <span>保存后重启子进程使新配置生效</span>
                  </label>
                  <div>
                    <button type="submit" class="btn btn-primary">保存配置</button>
                  </div>
                </form>
              `
              : `
                <form id="formExtConfigYAML" style="display:flex;flex-direction:column;gap:12px;">
                  <div class="field">
                    <label for="extRawYAML">plugin.yaml 完整源码</label>
                    <textarea id="extRawYAML" class="mono" rows="14" spellcheck="false">${esc(rawYaml)}</textarea>
                  </div>
                  <label class="check-row">
                    <input type="checkbox" id="extYamlRestartAfterSave" checked>
                    <span>保存后重启子进程生效</span>
                  </label>
                  <div>
                    <button type="submit" class="btn btn-primary">保存 plugin.yaml</button>
                  </div>
                </form>
              `
          )}
        </div>
      </div>
    `;
  }

  container.innerHTML = `
    <div class="plugin-detail-grid">
      <div>${settingsHTML}</div>
      <div>${metaCardHTML}</div>
    </div>
  `;

  // Bind detail form handlers
  if ($('formPluginDebounce')) {
    $('formPluginDebounce').addEventListener('submit', async (e) => {
      e.preventDefault();
      await saveBuiltinPluginDetail('debounce', {
        enabled: p.enabled,
        wait_ms: parseInt($('pdWaitMs').value, 10) || 0,
      });
    });
  }
  if ($('formPluginMemInject')) {
    $('formPluginMemInject').addEventListener('submit', async (e) => {
      e.preventDefault();
      await saveBuiltinPluginDetail('memory_inject', {
        enabled: p.enabled,
        recent_messages: parseInt($('pdMemRecent').value, 10) || 20,
      });
    });
  }
  if ($('formPluginHumanSplit')) {
    $('formPluginHumanSplit').addEventListener('submit', async (e) => {
      e.preventDefault();
      await saveBuiltinPluginDetail('human_split', {
        enabled: p.enabled,
        min_delay_ms: parseInt($('pdSplitMin').value, 10) || 0,
        max_delay_ms: parseInt($('pdSplitMax').value, 10) || 0,
      });
    });
  }
  if ($('formPluginDreamConfig')) {
    $('formPluginDreamConfig').addEventListener('submit', async (e) => {
      e.preventDefault();
      try {
        const res = await api('/api/config/dream', {
          method: 'POST',
          body: JSON.stringify({
            idle_minutes: parseInt($('pdDreamIdle').value, 10) || 5,
            min_new_messages: parseInt($('pdDreamMinMsgs').value, 10) || 3,
            deep_dream_cron: $('pdDreamCron').value.trim(),
          }),
        });
        state.dreamSettings = res.dream_settings || state.dreamSettings;
        showToast('做梦参数已保存并立即生效');
        await loadState(true);
      } catch (err) {
        showToast('保存做梦参数失败: ' + err.message);
      }
    });
  }
  if ($('btnPluginDreamNow')) {
    $('btnPluginDreamNow').addEventListener('click', async () => {
      const convKey = $('pdDreamConvSelect').value;
      if (!convKey) return;
      showToast(`正在为 ${convKey} 执行做梦复盘...`);
      try {
        const res = await api('/api/dream', {
          method: 'POST',
          body: JSON.stringify({ conv_key: convKey, force: true }),
        });
        const rep = res.report || {};
        showToast(rep.summary || rep.skip_reason || '做梦完成');
        await loadState(true);
      } catch (err) {
        showToast('做梦失败: ' + err.message);
      }
    });
  }

  // External plugin controls
  if ($('extLifecycleToggle')) {
    $('extLifecycleToggle').addEventListener('change', (e) => {
      togglePluginEnabled(p.name, 'external', e.target.checked);
    });
  }
  if ($('btnExtRestart')) {
    $('btnExtRestart').addEventListener('click', async () => {
      try {
        await api('/api/plugins/external/restart', {
          method: 'POST',
          body: JSON.stringify({ name: p.name }),
        });
        showToast(`外部插件 ${p.name} 已重启`);
        await loadState(true);
      } catch (err) {
        showToast('重启失败: ' + err.message);
      }
    });
  }
  if ($('btnExtRefresh')) {
    $('btnExtRefresh').addEventListener('click', () => fetchExternalManifest(p.name));
  }
  container.querySelectorAll('[data-ext-mode]').forEach((btn) => {
    btn.addEventListener('click', () => {
      state.externalConfigMode = btn.dataset.extMode;
      renderPluginDetail(false);
    });
  });
  if ($('formExtConfigForm')) {
    $('formExtConfigForm').addEventListener('submit', async (e) => {
      e.preventDefault();
      let parsedCfg = {};
      try {
        parsedCfg = JSON.parse($('extConfigJSON').value || '{}');
      } catch (err) {
        showToast('JSON 格式错误: ' + err.message);
        return;
      }
      try {
        await api('/api/plugins/external/config', {
          method: 'PUT',
          body: JSON.stringify({
            name: p.name,
            timeout_sec: parseInt($('extTimeoutSec').value, 10) || 10,
            config: parsedCfg,
            restart: $('extRestartAfterSave').checked,
          }),
        });
        showToast(`外部插件 ${p.name} 配置已保存`);
        await fetchExternalManifest(p.name);
        await loadState(true);
      } catch (err) {
        showToast('保存配置失败: ' + err.message);
      }
    });
  }
  if ($('formExtConfigYAML')) {
    $('formExtConfigYAML').addEventListener('submit', async (e) => {
      e.preventDefault();
      try {
        await api('/api/plugins/external/config', {
          method: 'PUT',
          body: JSON.stringify({
            name: p.name,
            raw_yaml: $('extRawYAML').value,
            restart: $('extYamlRestartAfterSave').checked,
          }),
        });
        showToast(`外部插件 ${p.name} 的 plugin.yaml 已保存`);
        await fetchExternalManifest(p.name);
        await loadState(true);
      } catch (err) {
        showToast('保存 YAML 失败: ' + err.message);
      }
    });
  }

  if (isInitial && !isBuiltin && !state.externalManifest) {
    // Manifest fetch runs from openPluginDetail
  }
}

async function saveBuiltinPluginDetail(name, fields) {
  try {
    const res = await api('/api/plugins/builtin', {
      method: 'POST',
      body: JSON.stringify({ name, ...fields }),
    });
    if (res.plugins) state.plugins = res.plugins;
    if (res.builtin_config) state.builtinPluginConfig = res.builtin_config;
    showToast(`插件 ${name} 参数已热更新并写入 config.yaml`);
    await loadState(true);
  } catch (err) {
    showToast('保存失败: ' + err.message);
  }
}

// ============================================================
// MODULE 4: System Settings
// ============================================================

function renderSettings() {
  const l = state.llmSettings;
  if (l) {
    $('setBaseURL').value = l.base_url || '';
    $('setModel').value = l.model || '';
    $('setTimeout').value = l.timeout_sec || 45;
    $('setAPIKey').value = '';
    $('setKeyHint').textContent = l.api_key_hint ? `(当前: ${l.api_key_hint})` : '';
    $('settingsKeyPill').textContent = l.api_key_configured ? 'API Key 已就绪' : '未配置 API Key';
    $('settingsKeyPill').className = l.api_key_configured ? 'pill ok' : 'pill warn';
    $('setPlannerModel').value = l.planner_model || '';
    $('setReplyerModel').value = l.replyer_model || '';
    $('setMemoryModel').value = l.memory_model || '';
    $('setPlannerTemp').value = l.planner_temp ?? 0.3;
    $('setReplyerTemp').value = l.replyer_temp ?? 0.85;
    $('setMemoryTemp').value = l.memory_temp ?? 0.2;
  }

  $('envInfoRows').innerHTML = `
    <div class="env-row"><span>智能体名称</span><strong>${esc(state.agentName)}</strong></div>
    <div class="env-row"><span>数据目录 (data_dir)</span><span class="mono">${esc(state.dataDir)}</span></div>
    <div class="env-row"><span>控制台监听地址</span><span class="mono">${esc(state.dashboardAddr || '-')}</span></div>
    <div class="env-row"><span>访问密码保护</span><span class="pill ${state.authRequired ? 'ok' : 'warn'}">${state.authRequired ? '已开启' : '未设置'}</span></div>
  `;
}

// ============================================================
// SSE Live Events
// ============================================================

function connectSSE() {
  if (state.sse) state.sse.close();
  const sse = new EventSource('/api/events', { withCredentials: true });
  state.sse = sse;

  sse.addEventListener('connected', () => {
    $('sseDot').className = 'dot ok';
    $('sseText').textContent = '实时在线';
  });

  sse.addEventListener('message', (e) => {
    try {
      const ev = JSON.parse(e.data);
      if (ev && ev.data) appendMessageLive(ev.data);
    } catch (_) {}
  });

  sse.addEventListener('trace', (e) => {
    try {
      const ev = JSON.parse(e.data);
      if (ev && ev.data) upsertTrace(ev.data);
    } catch (_) {}
  });

  sse.addEventListener('dream', (e) => {
    try {
      const ev = JSON.parse(e.data);
      if (ev && ev.data) {
        state.dreamLogs.unshift(ev.data);
        renderOverview();
        if (state.activeView === 'plugins' && state.activePluginDetail === 'dream_memory') {
          const tl = $('pluginDreamTimeline');
          if (tl) tl.innerHTML = renderDreamTimelineHTML();
        }
        if (!ev.data.skipped && !ev.data.error) {
          showToast('做梦复盘完成：' + (ev.data.summary || '记忆已更新'));
        }
      }
    } catch (_) {}
  });

  sse.addEventListener('contacts_updated', () => loadState(true).catch(() => {}));
  sse.addEventListener('plugins_updated', () => loadState(true).catch(() => {}));
  sse.addEventListener('channel_status', () => loadState(true).catch(() => {}));

  sse.onerror = () => {
    $('sseDot').className = 'dot warn';
    $('sseText').textContent = '重连中...';
  };
}

// ============================================================
// Global Event Bindings
// ============================================================

function bindEvents() {
  window.addEventListener('hashchange', () => applyHashRoute(window.location.hash));

  // Primary navigation rail
  document.querySelectorAll('.nav-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      const target = btn.dataset.nav;
      if (target === 'plugins') {
        navigateTo('plugins', { plugin: '' });
      } else {
        navigateTo(target);
      }
    });
  });

  // Overview quick actions
  $('btnRefreshOverview').addEventListener('click', () => loadState(true));
  $('btnOverviewToContacts').addEventListener('click', () => {
    navigateTo('comm', { commTab: 'contacts' });
  });

  // Communicator segmented tabs
  document.querySelectorAll('[data-comm-tab]').forEach((btn) => {
    btn.addEventListener('click', () => {
      state.commTab = btn.dataset.commTab;
      applyActiveViewDOM();
    });
  });

  // Jump from Chat header -> Contacts detail
  $('btnJumpToContact').addEventListener('click', () => {
    const conv = getActiveConv();
    if (!conv) return;
    const kind = conv.kind === 'group' ? 'group' : 'person';
    navigateTo('comm', { commTab: 'contacts' });
    selectContact(kind, conv.id, 'visual');
  });

  // Chat composer events
  $('btnSend').addEventListener('click', sendMessage);
  $('msgInput').addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      sendMessage();
    }
  });
  $('msgInput').addEventListener('paste', (e) => {
    for (const item of ((e.clipboardData || {}).items || [])) {
      if (item.type && item.type.startsWith('image/')) {
        readImageFile(item.getAsFile());
        e.preventDefault();
        break;
      }
    }
  });
  $('btnUploadImg').addEventListener('click', () => $('imgInput').click());
  $('imgInput').addEventListener('change', (e) => {
    if (e.target.files && e.target.files[0]) readImageFile(e.target.files[0]);
  });
  $('btnRemoveImg').addEventListener('click', clearPendingImage);
  $('speakerSelect').addEventListener('change', (e) => {
    const opt = e.target.selectedOptions[0];
    state.groupSpeakerAccount = e.target.value;
    state.groupSpeakerName = opt ? (opt.dataset.name || '') : '';
  });

  // WebChat New Test Identity modal
  $('btnNewIdentityChat').addEventListener('click', () => {
    $('newAccountInput').value = '';
    $('newNameInput').value = '';
    openModal('idModal');
    setTimeout(() => $('newAccountInput').focus(), 50);
  });
  $('idForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      const targetCh = state.activeChatChannel || 'webchat';
      const res = await api('/api/identities', {
        method: 'POST',
        body: JSON.stringify({
          channel: targetCh,
          account: $('newAccountInput').value.trim(),
          name: $('newNameInput').value.trim(),
        }),
      });
      closeModal('idModal');
      showToast(res.created ? `已自动建档陌生人: ${res.person.id}.md` : `已切换到: ${res.person.name}`);
      await loadState(true);
      const chRes = res.channel || targetCh;
      state.activeChatChannel = chRes;
      state.activeConvKey = res.conv_key;
      navigateTo('comm', { commTab: 'chat', channel: chRes });
      await selectConversation(res.conv_key);
    } catch (err) {
      showToast('创建身份失败: ' + err.message);
    }
  });

  // Contacts search & mode switch
  $('contactSearchInput').addEventListener('input', (e) => {
    state.contactSearch = e.target.value;
    renderContactsList();
  });
  $('contactModeToggle').querySelectorAll('[data-contact-mode]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const mode = btn.dataset.contactMode;
      state.contactViewMode = mode;
      renderContactDetail();
      if (mode === 'markdown') {
        loadRawCard(state.selectedContact.kind, state.selectedContact.id);
      }
    });
  });
  $('btnReloadCard').addEventListener('click', () => {
    loadRawCard(state.selectedContact.kind, state.selectedContact.id);
  });
  $('btnSaveCard').addEventListener('click', saveRawCard);

  // Create Person modal
  $('btnOpenCreatePerson').addEventListener('click', () => {
    $('createPersonForm').reset();
    openModal('createPersonModal');
    setTimeout(() => $('cpName').focus(), 50);
  });
  $('createPersonForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const aliases = $('cpAliases').value.split(/[,，]/).map((s) => s.trim()).filter(Boolean);
    const bindings = [];
    const ch = $('cpChannel').value;
    const acc = $('cpAccount').value.trim();
    if (ch && acc) bindings.push({ channel: ch, account: acc });
    try {
      const res = await api('/api/contacts/people', {
        method: 'POST',
        body: JSON.stringify({
          id: $('cpId').value.trim(),
          name: $('cpName').value.trim(),
          relation: $('cpRelation').value.trim(),
          aliases,
          bindings,
          owner_notes: $('cpOwnerNotes').value,
        }),
      });
      closeModal('createPersonModal');
      showToast(`已创建人物档案: ${(res.person && res.person.name) || $('cpName').value.trim()}`);
      await loadState(true);
      if (res.person && res.person.id) {
        selectContact('person', res.person.id, 'visual');
      }
    } catch (err) {
      showToast('创建人物失败: ' + err.message);
    }
  });

  // Create Group modal
  $('btnOpenCreateGroup').addEventListener('click', () => {
    $('createGroupForm').reset();
    openModal('createGroupModal');
    setTimeout(() => $('cgName').focus(), 50);
  });
  $('createGroupForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const bindings = [];
    const ch = $('cgChannel').value;
    const acc = $('cgAccount').value.trim();
    if (ch && acc) bindings.push({ channel: ch, account: acc });
    try {
      const res = await api('/api/contacts/groups', {
        method: 'POST',
        body: JSON.stringify({
          id: $('cgId').value.trim(),
          name: $('cgName').value.trim(),
          bindings,
          owner_notes: $('cgOwnerNotes').value,
        }),
      });
      closeModal('createGroupModal');
      showToast(`已创建群聊档案: ${(res.group && res.group.name) || $('cgName').value.trim()}`);
      await loadState(true);
      if (res.group && res.group.id) {
        selectContact('group', res.group.id, 'visual');
      }
    } catch (err) {
      showToast('创建群聊失败: ' + err.message);
    }
  });

  // Merge Person modal
  $('mergePersonForm').addEventListener('submit', submitMergePerson);

  // Channel Config modal
  $('channelConfigForm').addEventListener('submit', submitChannelConfig);

  // Plugins filter & back button
  $('pluginFilterBar').querySelectorAll('[data-plugin-filter]').forEach((btn) => {
    btn.addEventListener('click', () => {
      state.pluginFilter = btn.dataset.pluginFilter;
      $('pluginFilterBar').querySelectorAll('[data-plugin-filter]').forEach((b) => {
        b.classList.toggle('active', b.dataset.pluginFilter === state.pluginFilter);
      });
      renderPluginsList();
    });
  });
  $('btnBackToPlugins').addEventListener('click', () => {
    navigateTo('plugins', { plugin: '' });
  });

  // Settings LLM form & shortcuts
  $('llmSettingsForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      const res = await api('/api/config/llm', {
        method: 'POST',
        body: JSON.stringify({
          base_url: $('setBaseURL').value.trim(),
          model: $('setModel').value.trim(),
          api_key: $('setAPIKey').value.trim(),
          timeout_sec: parseInt($('setTimeout').value, 10) || 45,
          planner_model: $('setPlannerModel').value.trim(),
          replyer_model: $('setReplyerModel').value.trim(),
          memory_model: $('setMemoryModel').value.trim(),
          planner_temp: parseFloat($('setPlannerTemp').value),
          replyer_temp: parseFloat($('setReplyerTemp').value),
          memory_temp: parseFloat($('setMemoryTemp').value),
        }),
      });
      state.llmSettings = res.llm_settings;
      renderAPIStatus();
      renderSettings();
      showToast('LLM 配置已保存并立即生效');
    } catch (err) {
      showToast('保存 LLM 配置失败: ' + err.message);
    }
  });

  $('btnSettingsEditSelf').addEventListener('click', () => {
    navigateTo('comm', { commTab: 'contacts' });
    selectContact('self', 'self', 'markdown');
  });
  $('btnSettingsOpenDream').addEventListener('click', () => {
    navigateTo('plugins', { plugin: 'dream_memory' });
  });

  // Login & Logout
  $('loginForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    $('loginError').style.display = 'none';
    try {
      await api('/api/login', {
        method: 'POST',
        body: JSON.stringify({ password: $('loginPassword').value }),
      });
      hideLoginOverlay();
      applyHashRoute(window.location.hash);
      await loadState(false);
      connectSSE();
      showToast('登录成功');
    } catch (err) {
      $('loginError').textContent = err.message || '密码错误';
      $('loginError').style.display = 'block';
    }
  });

  $('btnLogout').addEventListener('click', async () => {
    await api('/api/logout', { method: 'POST' }).catch(() => {});
    showLoginOverlay();
  });

  // Modal close buttons & backdrop click & Escape shortcut
  document.querySelectorAll('[data-close-modal]').forEach((btn) => {
    btn.addEventListener('click', () => closeModal(btn.dataset.closeModal));
  });
  document.querySelectorAll('.overlay').forEach((ov) => {
    ov.addEventListener('click', (e) => {
      if (e.target === ov && ov.id !== 'loginOverlay') {
        ov.classList.remove('show');
      }
    });
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') closeAllModals();
  });
}

bindEvents();
checkAuthAndBoot();
