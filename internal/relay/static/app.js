(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);
  const session = {
    authenticated: false,
    data: null,
    timer: null,
    noticeTimer: null,
    pollErrorShown: false,
    live: {
      browser: null,
      ws: null,
      jobId: null,
      running: false,
      ready: false,
      stopping: false,
      closeAfterDone: false,
      buffer: "",
      decoder: null,
      frame: null,
      viewport: null,
      lastWheel: 0,
    },
  };

  async function api(path, options = {}) {
    const opts = {
      credentials: "same-origin",
      ...options,
      headers: { ...(options.headers || {}) },
    };
    if (opts.body !== undefined && typeof opts.body !== "string") {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(opts.body);
    }
    const res = await fetch(path, opts);
    const text = await res.text();
    let data = null;
    if (text) {
      try {
        data = JSON.parse(text);
      } catch {
        data = null;
      }
    }
    if (!res.ok) {
      const err = new Error((data && data.error) || `请求失败 (${res.status})`);
      err.status = res.status;
      throw err;
    }
    return data;
  }

  function flash(message, kind = "ok") {
    const el = $("notice");
    el.textContent = message;
    el.className = `notice${kind === "error" ? " is-error" : kind === "ok" ? " is-ok" : ""}`;
    el.hidden = false;
    if (session.noticeTimer) {
      clearTimeout(session.noticeTimer);
    }
    session.noticeTimer = setTimeout(() => {
      el.hidden = true;
    }, 4200);
  }

  function showLogin() {
    hideLive();
    session.authenticated = false;
    session.data = null;
    if (session.timer) {
      clearInterval(session.timer);
      session.timer = null;
    }
    $("dashboard").hidden = true;
    $("login-view").hidden = false;
    $("logout-button").hidden = true;
    $("public-url").textContent = "";
  }

  function showDashboard() {
    session.authenticated = true;
    $("login-view").hidden = true;
    $("dashboard").hidden = false;
    $("logout-button").hidden = false;
    if (!session.timer) {
      session.timer = setInterval(poll, 2500);
    }
  }

  async function boot() {
    try {
      await api("/api/session");
      showDashboard();
      await refresh();
    } catch {
      showLogin();
    }
  }

  async function refresh() {
    if (!session.authenticated) {
      return;
    }
    try {
      session.data = await api("/api/admin/state");
      session.pollErrorShown = false;
      render(session.data);
    } catch (err) {
      if (err.status === 401) {
        showLogin();
        return;
      }
      if (!session.pollErrorShown) {
        session.pollErrorShown = true;
        flash(`relay 状态读取失败：${err.message}`, "error");
      }
    }
  }

  function poll() {
    if (document.hidden) {
      return;
    }
    const active = document.activeElement;
    if (active && active.tagName === "SELECT") {
      return;
    }
    refresh();
  }

  function render(data) {
    if (!data) {
      return;
    }
    $("public-url").textContent = data.public_url || "-";
    $("stat-agents").textContent = String(data.agents.filter((a) => a.online).length);
    $("stat-browsers").textContent = String(data.browsers.filter((b) => b.online).length);
    $("stat-running").textContent = String(data.running.length);
    $("stat-recent").textContent = String(data.recent.length);
    renderLines(data);
    renderBrowsers(data);
    renderJobs(data);
  }

  function makeStatusDot(online, busy) {
    const dot = document.createElement("span");
    dot.className = `status-dot${busy ? " is-busy" : online ? " is-online" : ""}`;
    dot.setAttribute("aria-hidden", "true");
    return dot;
  }

  function makeMeta(text) {
    const meta = document.createElement("div");
    meta.className = "meta";
    meta.textContent = text;
    return meta;
  }

  function renderLines(data) {
    const list = $("line-list");
    list.replaceChildren();
    if (data.agents.length === 0) {
      const empty = document.createElement("p");
      empty.className = "empty-note";
      empty.textContent = "还没有 agent。先在右边签发一条新线路。";
      list.append(empty);
      return;
    }
    for (const agent of data.agents) {
      const row = document.createElement("div");
      row.className = "line-row";

      const agentBlock = document.createElement("div");
      agentBlock.className = "agent-block";
      const main = document.createElement("div");
      main.className = "line-main";
      main.append(makeStatusDot(agent.online, agent.active_jobs > 0));
      const id = document.createElement("span");
      id.className = "entity-id";
      id.textContent = agent.id;
      main.append(id);
      agentBlock.append(main);

      let metaText = "离线";
      if (agent.online) {
        metaText = `在线 · ${agent.connections} 条连接`;
        if (agent.active_jobs > 0) {
          metaText += ` · 运行中 ${agent.active_jobs}`;
        }
      } else if (agent.last_seen) {
        metaText = `离线 · 最近连接 ${formatDateTime(agent.last_seen)}`;
      }
      agentBlock.append(makeMeta(metaText));
      row.append(agentBlock);

      const wire = document.createElement("div");
      wire.className = "line-wire";
      wire.setAttribute("aria-hidden", "true");
      row.append(wire);

      const select = document.createElement("select");
      select.className = "browser-select";
      select.setAttribute("aria-label", `为 ${agent.id} 选择浏览器`);

      const none = document.createElement("option");
      none.value = "";
      none.textContent = "未接线";
      select.append(none);
      for (const browser of data.browsers) {
        const option = document.createElement("option");
        option.value = browser.id;
        option.textContent = `${browser.id} · ${browser.online ? "在线" : "离线"}`;
        select.append(option);
      }
      select.value = agent.route || "";
      select.addEventListener("change", async () => {
        const browserId = select.value;
        select.disabled = true;
        try {
          session.data = await api("/api/admin/routes", {
            method: "POST",
            body: { agent_id: agent.id, browser_id: browserId },
          });
          render(session.data);
          flash(
            browserId ? `已将 ${agent.id} 接到 ${browserId}` : `已断开 ${agent.id} 的线路`,
            "ok"
          );
        } catch (err) {
          flash(`接线失败：${err.message}`, "error");
          await refresh();
        }
      });
      row.append(select);
      list.append(row);
    }
  }

  function renderBrowsers(data) {
    const list = $("browser-list");
    list.replaceChildren();
    if (data.browsers.length === 0) {
      const empty = document.createElement("p");
      empty.className = "empty-note";
      empty.textContent = "还没有 browser。签发令牌后，让 Windows connector 连上来。";
      list.append(empty);
      return;
    }
    for (const browser of data.browsers) {
      const card = document.createElement("div");
      card.className = "browser-card";
      const head = document.createElement("div");
      head.className = "browser-head";
      head.append(makeStatusDot(browser.online, Boolean(browser.active_job)));
      const id = document.createElement("span");
      id.className = "entity-id";
      id.textContent = browser.id;
      head.append(id);
      card.append(head);

      const details = [];
      if (browser.online) {
        const host = [browser.hostname, browser.os && browser.arch ? `${browser.os}/${browser.arch}` : browser.os]
          .filter(Boolean)
          .join(" · ");
        details.push(host || "connector 已连接");
        const versions = [];
        if (browser.ego_version) {
          versions.push(`ego ${browser.ego_version}`);
        }
        if (browser.connector_version) {
          versions.push(`connector ${browser.connector_version}`);
        }
        if (Array.isArray(browser.capabilities) && browser.capabilities.length > 0) {
          versions.push(`能力 ${browser.capabilities.join("/")}`);
        }
        if (versions.length > 0) {
          details.push(versions.join(" · "));
        }
        if (browser.active_job) {
          details.push(`正在运行 ${browser.active_job}`);
        }
        if (browser.file_root) {
          details.push(`文件根目录 ${browser.file_root}`);
        }
      } else {
        details.push(browser.last_seen ? `等待 connector · 最近在线 ${formatDateTime(browser.last_seen)}` : "等待 connector 连接");
      }
      for (const text of details) {
        const detail = document.createElement("div");
        detail.className = "browser-detail";
        detail.textContent = text;
        card.append(detail);
      }

      const canLive = Array.isArray(browser.capabilities) && browser.capabilities.includes("live");
      const liveButton = document.createElement("button");
      liveButton.type = "button";
      liveButton.className = "button-secondary live-button";
      if (!browser.online) {
        liveButton.textContent = "浏览器离线";
        liveButton.disabled = true;
      } else if (!canLive) {
        liveButton.textContent = "升级 connector 后可用";
        liveButton.disabled = true;
        liveButton.title = "当前 connector 不支持实时画面与接管";
      } else if (browser.active_job) {
        liveButton.textContent = "浏览器正忙";
        liveButton.disabled = true;
        liveButton.title = "等当前任务结束或交回后再接管";
      } else {
        liveButton.textContent = "实时接管";
        liveButton.addEventListener("click", () => openLive(browser));
      }
      card.append(liveButton);
      list.append(card);
    }
  }

  function renderJobs(data) {
    const body = $("jobs-body");
    body.replaceChildren();
    const jobs = [...data.running, ...data.recent].sort((a, b) => {
      return Date.parse(b.started_at) - Date.parse(a.started_at);
    });
    $("jobs-count").textContent = String(jobs.length);
    if (jobs.length === 0) {
      $("jobs-empty").hidden = false;
      return;
    }
    $("jobs-empty").hidden = true;
    for (const job of jobs.slice(0, 30)) {
      const tr = document.createElement("tr");
      tr.title = job.id;

      const time = document.createElement("td");
      time.className = "mono";
      time.textContent = formatDateTime(job.started_at);
      tr.append(time);

      const agent = document.createElement("td");
      agent.className = "mono";
      agent.textContent = job.agent_id;
      tr.append(agent);

      const browser = document.createElement("td");
      browser.className = "mono";
      browser.textContent = job.browser_id;
      tr.append(browser);

      const status = document.createElement("td");
      const label = document.createElement("span");
      const running = job.status === "running";
      const failed = job.status === "failed";
      label.className = `job-status ${running ? "is-running" : failed ? "is-failed" : "is-ok"}`;
      label.textContent = running ? "运行中" : failed ? "失败" : "完成";
      status.append(label);
      if (job.error) {
        const error = document.createElement("span");
        error.className = "job-error";
        error.textContent = job.error;
        status.append(error);
      }
      tr.append(status);

      const duration = document.createElement("td");
      duration.className = "mono";
      duration.textContent = formatDuration(job.duration_ms);
      tr.append(duration);

      const code = document.createElement("td");
      code.className = "mono";
      code.textContent = running ? "—" : String(job.code);
      tr.append(code);
      body.append(tr);
    }
  }

  function formatDateTime(value) {
    if (!value) {
      return "—";
    }
    const d = new Date(value);
    if (Number.isNaN(d.getTime())) {
      return value;
    }
    return d.toLocaleString("zh-CN", {
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
      hour12: false,
    });
  }

  function formatDuration(ms) {
    const value = Number(ms) || 0;
    if (value < 1000) {
      return `${value} ms`;
    }
    if (value < 60000) {
      return `${(value / 1000).toFixed(1)} s`;
    }
    const minutes = Math.floor(value / 60000);
    const seconds = Math.round((value % 60000) / 1000);
    return `${minutes}m ${seconds}s`;
  }

  function showToken(containerId, kind, id, token) {
    const box = $(containerId);
    box.replaceChildren();
    box.hidden = false;

    const head = document.createElement("div");
    head.className = "token-head";
    const title = document.createElement("span");
    title.textContent = `${kind} ${id} 的令牌`;
    const copy = document.createElement("button");
    copy.type = "button";
    copy.className = "copy-button";
    copy.textContent = "复制";
    copy.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(token);
        flash("令牌已复制", "ok");
      } catch {
        flash("复制失败，请手动选择令牌", "error");
      }
    });
    head.append(title, copy);
    box.append(head);

    const code = document.createElement("code");
    code.className = "token-value";
    code.textContent = token;
    box.append(code);

    const warning = document.createElement("p");
    warning.className = "token-warning";
    warning.textContent =
      kind === "agent"
        ? "只显示这一次。写入 ~/.config/ego-relay/agent.json 的 token 字段。"
        : "只显示这一次。写入 Windows connector 的 connector.json 的 token 字段。";
    box.append(warning);
  }

  function setLiveStatus(message, kind = "") {
    const el = $("live-status");
    el.textContent = message;
    el.className = `live-status${kind === "error" ? " is-error" : kind === "ok" ? " is-ok" : ""}`;
  }

  function updateLiveStartButton() {
    const live = session.live;
    const browser = live.browser;
    const button = $("live-start-button");
    if (!browser) {
      button.disabled = true;
      button.textContent = "开始画面";
      return;
    }
    const canLive = Array.isArray(browser.capabilities) && browser.capabilities.includes("live");
    button.disabled = live.running || !browser.online || Boolean(browser.active_job) || !canLive;
    if (live.running) {
      button.textContent = "连接中...";
    } else if (!browser.online) {
      button.textContent = "浏览器离线";
    } else if (!canLive) {
      button.textContent = "需升级 connector";
    } else if (browser.active_job) {
      button.textContent = "浏览器正忙";
    } else {
      button.textContent = "开始画面";
    }
  }

  function hideLive() {
    const live = session.live;
    if (!live) {
      return;
    }
    const ws = live.ws;
    live.ws = null;
    live.running = false;
    live.ready = false;
    live.stopping = false;
    live.closeAfterDone = false;
    live.failed = false;
    live.buffer = "";
    live.decoder = null;
    live.frame = null;
    live.viewport = null;
    live.jobId = null;
    if (ws) {
      try {
        ws.close();
      } catch {
        // The socket is already gone.
      }
    }
    $("live-layer").hidden = true;
    $("live-start-form").hidden = false;
    $("live-toolbar").hidden = true;
    $("live-stage").hidden = true;
    $("live-text-form").hidden = true;
    $("live-frame").removeAttribute("src");
  }

  function openLive(browser) {
    hideLive();
    const live = session.live;
    live.browser = browser;
    live.failed = false;
    live.lastWheel = 0;
    const parts = [browser.id];
    if (browser.hostname) parts.push(browser.hostname);
    if (browser.os) parts.push(browser.arch ? `${browser.os}/${browser.arch}` : browser.os);
    $("live-sub").textContent = parts.join(" · ");
    $("live-space").value = "";
    $("live-url").value = "";
    $("live-frame").removeAttribute("src");
    $("live-layer").hidden = false;
    updateLiveStartButton();
    const canLive = Array.isArray(browser.capabilities) && browser.capabilities.includes("live");
    if (!browser.online) {
      setLiveStatus("浏览器离线；等 connector 连上来后再打开。", "error");
    } else if (!canLive) {
      setLiveStatus("当前 connector 不支持实时画面；更新 Windows/Mac connector 后再试。", "error");
    } else if (browser.active_job) {
      setLiveStatus(`浏览器正在运行 ${browser.active_job}；等任务结束或 agent 交回后再接管。`, "error");
    } else {
      setLiveStatus("可选 Space，然后点“开始画面”。留空会自动接管最近的 agent Space。");
    }
  }

  function decodeBase64(data) {
    const binary = atob(data || "");
    const bytes = new Uint8Array(binary.length);
    for (let i = 0; i < binary.length; i += 1) {
      bytes[i] = binary.charCodeAt(i);
    }
    return bytes;
  }

  function decodeBase64Text(data) {
    return new TextDecoder("utf-8").decode(decodeBase64(data));
  }

  function sendLiveCommand(command) {
    const ws = session.live.ws;
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      return false;
    }
    ws.send(JSON.stringify({ type: "live_input", payload: JSON.stringify(command) }));
    return true;
  }

  function appendLiveOutput(data) {
    const live = session.live;
    if (!live.decoder) {
      live.decoder = new TextDecoder("utf-8");
    }
    live.buffer += live.decoder.decode(decodeBase64(data), { stream: true });
    let newline;
    while ((newline = live.buffer.indexOf("\n")) >= 0) {
      const line = live.buffer.slice(0, newline).trim();
      live.buffer = live.buffer.slice(newline + 1);
      if (line) {
        handleLiveLine(line);
      }
    }
  }

  function handleLiveLine(line) {
    let event;
    try {
      event = JSON.parse(line);
    } catch {
      return;
    }
    const live = session.live;
    switch (event.type) {
      case "ready":
        live.ready = true;
        $("live-start-form").hidden = true;
        $("live-toolbar").hidden = false;
        $("live-stage").hidden = false;
        $("live-text-form").hidden = false;
        $("live-stop-button").disabled = false;
        setLiveStatus(`已接管 Space ${event.space || "?"} · page ${event.page || "?"}`, "ok");
        break;
      case "frame_start":
        live.frame = { id: event.id, chunks: [] };
        if (event.viewport) {
          live.viewport = event.viewport;
          if (document.activeElement !== $("live-url")) {
            $("live-url").value = event.viewport.url || "";
          }
        }
        break;
      case "frame_chunk":
        if (live.frame && live.frame.id === event.id) {
          live.frame.chunks.push(event.data);
        }
        break;
      case "frame_end":
        if (live.frame && live.frame.id === event.id) {
          $("live-frame").src = `data:image/png;base64,${live.frame.chunks.join("")}`;
          live.frame = null;
        }
        break;
      case "error":
        setLiveStatus(event.message || "远端实时会话出错", "error");
        break;
      case "handoff":
        setLiveStatus("已交回用户控制，页面保留在 Space 中。", "ok");
        break;
      default:
        break;
    }
  }

  function finishLive(msg) {
    const live = session.live;
    live.running = false;
    live.ready = false;
    live.stopping = false;
    if (msg.error || msg.code) {
      setLiveStatus(`实时会话结束：${msg.error || `exit ${msg.code}`}`, "error");
    }
    const ws = live.ws;
    live.ws = null;
    if (ws) {
      try {
        ws.close();
      } catch {
        // already closed
      }
    }
    $("live-stop-button").disabled = true;
    if (live.closeAfterDone) {
      hideLive();
      return;
    }
    $("live-start-form").hidden = false;
    updateLiveStartButton();
    refresh().catch(() => {});
  }

  function handleLiveServerMessage(raw) {
    let msg;
    try {
      msg = JSON.parse(raw);
    } catch {
      return;
    }
    const live = session.live;
    switch (msg.type) {
      case "started":
        live.jobId = msg.job_id;
        break;
      case "stdout":
        appendLiveOutput(msg.data);
        break;
      case "stderr": {
        const text = decodeBase64Text(msg.data).trim();
        if (text) {
          setLiveStatus(text.slice(0, 800), "error");
        }
        break;
      }
      case "done":
        finishLive(msg);
        break;
      case "error":
        live.failed = true;
        setLiveStatus(msg.error || "接管请求被拒绝", "error");
        break;
      default:
        break;
    }
  }

  function startLive(event) {
    event.preventDefault();
    const live = session.live;
    const browser = live.browser;
    if (!browser || live.running) {
      return;
    }
    const canLive = Array.isArray(browser.capabilities) && browser.capabilities.includes("live");
    if (!browser.online || browser.active_job || !canLive) {
      updateLiveStartButton();
      return;
    }
    const space = $("live-space").value.trim();
    const scheme = location.protocol === "https:" ? "wss:" : "ws:";
    const query = new URLSearchParams({ browser: browser.id });
    if (space) query.set("space", space);
    const ws = new WebSocket(`${scheme}//${location.host}/ws/viewer?${query.toString()}`);
    live.ws = ws;
    live.running = true;
    live.ready = false;
    live.stopping = false;
    live.closeAfterDone = false;
    live.failed = false;
    live.jobId = null;
    live.buffer = "";
    live.decoder = new TextDecoder("utf-8");
    live.frame = null;
    live.viewport = null;
    live.lastWheel = 0;
    $("live-start-form").hidden = true;
    $("live-toolbar").hidden = true;
    $("live-stage").hidden = true;
    $("live-text-form").hidden = true;
    $("live-url").value = "";
    updateLiveStartButton();
    setLiveStatus("正在请求 connector...");
    ws.onopen = () => {
      if (live.ws === ws) {
        setLiveStatus("已连上 relay，正在接管远端浏览器...");
      }
    };
    ws.onmessage = (event) => {
      if (live.ws === ws) {
        handleLiveServerMessage(event.data);
      }
    };
    ws.onerror = () => {
      if (live.ws === ws) {
        live.failed = true;
        setLiveStatus("WebSocket 连接出错", "error");
      }
    };
    ws.onclose = () => {
      if (live.ws !== ws) {
        return;
      }
      live.ws = null;
      live.running = false;
      live.ready = false;
      const wasStopping = live.stopping;
      live.stopping = false;
      $("live-stop-button").disabled = true;
      if (!live.failed && !wasStopping) {
        setLiveStatus("实时会话已结束；可关闭后重新开始。", "error");
      }
      live.failed = false;
      $("live-start-form").hidden = false;
      updateLiveStartButton();
      refresh().catch(() => {});
    };
  }

  function stopLive() {
    const live = session.live;
    if (!live.running || live.stopping) {
      return;
    }
    live.stopping = true;
    $("live-stop-button").disabled = true;
    if (sendLiveCommand({ op: "stop" })) {
      setLiveStatus("正在交回用户控制...");
    } else {
      setLiveStatus("连接已关闭", "error");
    }
  }

  function closeLiveModal() {
    const live = session.live;
    if (live.running) {
      live.closeAfterDone = true;
      stopLive();
      return;
    }
    hideLive();
  }

  function liveCoords(event) {
    const live = session.live;
    const img = $("live-frame");
    const viewport = live.viewport;
    const rect = img.getBoundingClientRect();
    if (!viewport || !viewport.width || !viewport.height || !rect.width || !rect.height) {
      return null;
    }
    let x = ((event.clientX - rect.left) / rect.width) * viewport.width;
    let y = ((event.clientY - rect.top) / rect.height) * viewport.height;
    x = Math.max(0, Math.min(viewport.width, x));
    y = Math.max(0, Math.min(viewport.height, y));
    return { x: Math.round(x * 100) / 100, y: Math.round(y * 100) / 100 };
  }

  function clickLive(event) {
    if (!session.live.ready) {
      return;
    }
    const point = liveCoords(event);
    if (point) {
      sendLiveCommand({ op: "click", x: point.x, y: point.y });
    }
  }

  function wheelLive(event) {
    if (!session.live.ready) {
      return;
    }
    event.preventDefault();
    const now = Date.now();
    if (now - session.live.lastWheel < 50) {
      return;
    }
    session.live.lastWheel = now;
    const point = liveCoords(event);
    if (point) {
      sendLiveCommand({ op: "wheel", x: point.x, y: point.y, dx: event.deltaX, dy: event.deltaY });
    }
  }

  function bindForms() {
    $("login-form").addEventListener("submit", async (event) => {
      event.preventDefault();
      const input = $("admin-token");
      const error = $("login-error");
      error.hidden = true;
      try {
        await api("/api/login", { method: "POST", body: { token: input.value.trim() } });
        input.value = "";
        showDashboard();
        await refresh();
      } catch (err) {
        error.textContent = err.message;
        error.hidden = false;
      }
    });

    $("logout-button").addEventListener("click", async () => {
      try {
        await api("/api/logout", { method: "POST", body: {} });
      } catch {
        // The local session is still discarded below.
      }
      showLogin();
    });

    $("create-agent-form").addEventListener("submit", async (event) => {
      event.preventDefault();
      const input = $("new-agent-id");
      const id = input.value.trim();
      const box = $("new-agent-token");
      box.hidden = true;
      if (!id) {
        return;
      }
      try {
        const result = await api("/api/admin/agents", { method: "POST", body: { id } });
        showToken("new-agent-token", "agent", result.id, result.token);
        input.value = "";
        await refresh();
      } catch (err) {
        flash(`创建 agent 失败：${err.message}`, "error");
      }
    });

    $("create-browser-form").addEventListener("submit", async (event) => {
      event.preventDefault();
      const input = $("new-browser-id");
      const id = input.value.trim();
      const box = $("new-browser-token");
      box.hidden = true;
      if (!id) {
        return;
      }
      try {
        const result = await api("/api/admin/browsers", { method: "POST", body: { id } });
        showToken("new-browser-token", "browser", result.id, result.token);
        input.value = "";
        await refresh();
      } catch (err) {
        flash(`创建 browser 失败：${err.message}`, "error");
      }
    });

    $("live-start-form").addEventListener("submit", startLive);
    $("live-close").addEventListener("click", closeLiveModal);
    $("live-stop-button").addEventListener("click", stopLive);
    $("live-url-form").addEventListener("submit", (event) => {
      event.preventDefault();
      let url = $("live-url").value.trim();
      if (!url) {
        return;
      }
      if (!/^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(url)) {
        url = `https://${url}`;
        $("live-url").value = url;
      }
      sendLiveCommand({ op: "goto", url });
    });
    $("live-reload-button").addEventListener("click", () => sendLiveCommand({ op: "reload" }));
    $("live-text-form").addEventListener("submit", (event) => {
      event.preventDefault();
      const input = $("live-text");
      const text = input.value;
      if (text && sendLiveCommand({ op: "text", text })) {
        input.value = "";
      }
    });
    for (const button of document.querySelectorAll("[data-live-key]")) {
      button.addEventListener("click", () => {
        sendLiveCommand({ op: "key", key: button.dataset.liveKey });
      });
    }
    $("live-frame").addEventListener("click", clickLive);
    $("live-frame").addEventListener("wheel", wheelLive, { passive: false });
  }

  bindForms();
  boot();
})();
