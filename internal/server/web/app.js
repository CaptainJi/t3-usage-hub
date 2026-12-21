(() => {
  "use strict";

  const TOKEN_KEY = "t3-usage-hub-token";
  const REFRESH_MS = 30000;
  const TYPE_LABELS = {
    newapi: "New API 中转站",
    minimax: "MiniMax M Plan",
  };

  const $ = (id) => document.getElementById(id);
  const el = (tag, className, text) => {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  };

  const els = {
    connPill: $("conn-pill"),
    updatedAt: $("updated-at"),
    authPanel: $("auth-panel"),
    authForm: $("auth-form"),
    tokenInput: $("token-input"),
    authError: $("auth-error"),
    errorBanner: $("error-banner"),
    summary: $("summary"),
    statAccounts: $("stat-accounts"),
    statSources: $("stat-sources"),
    statRefresh: $("stat-refresh"),
    statStale: $("stat-stale"),
    staleNote: $("stale-note"),
    accounts: $("accounts"),
    emptyState: $("empty-state"),
    sourcesBody: $("sources-body"),
    endpointUrl: $("endpoint-url"),
    copyEndpoint: $("copy-endpoint"),
    buildInfo: $("build-info"),
  };

  let token = sessionStorage.getItem(TOKEN_KEY) || "";
  let inFlight = false;

  function setPill(className, text) {
    els.connPill.className = "pill " + className;
    els.connPill.textContent = text;
  }

  function showError(message) {
    els.errorBanner.textContent = message;
    els.errorBanner.hidden = false;
  }

  function hideError() {
    els.errorBanner.hidden = true;
    els.errorBanner.textContent = "";
  }

  function showAuth(show, message) {
    const wasHidden = els.authPanel.hidden;
    els.authPanel.hidden = !show;
    if (!show) {
      els.authError.hidden = true;
      els.authError.textContent = "";
      return;
    }
    if (message) {
      els.authError.textContent = message;
      els.authError.hidden = false;
    } else {
      els.authError.hidden = true;
      els.authError.textContent = "";
    }
    if (wasHidden) els.tokenInput.focus();
  }

  function authHeaders() {
    const headers = { Accept: "application/json" };
    if (token) headers.Authorization = "Bearer " + token;
    return headers;
  }

  function parseDate(value) {
    if (!value) return null;
    const date = new Date(value);
    if (Number.isNaN(date.getTime()) || date.getFullYear() <= 1) return null;
    return date;
  }

  function formatTime(value, withSeconds) {
    const date = value instanceof Date ? value : parseDate(value);
    if (!date) return "—";
    const options = {
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
    };
    if (withSeconds) options.second = "2-digit";
    if (date.getFullYear() !== new Date().getFullYear()) options.year = "numeric";
    try {
      const formatted = new Intl.DateTimeFormat("zh-CN", options).format(date);
      return formatted.replace(/\//g, "-");
    } catch (_error) {
      return date.toLocaleString();
    }
  }

  function formatRelative(value) {
    const date = value instanceof Date ? value : parseDate(value);
    if (!date) return "";
    const ms = date.getTime() - Date.now();
    if (ms <= 0) return "已到重置时间";
    const totalMinutes = Math.ceil(ms / 60000);
    const days = Math.floor(totalMinutes / 1440);
    const hours = Math.floor((totalMinutes % 1440) / 60);
    const minutes = totalMinutes % 60;
    if (days > 0) return days + " 天 " + hours + " 小时";
    if (hours > 0) return hours + " 小时 " + minutes + " 分钟";
    return Math.max(1, minutes) + " 分钟";
  }

  function humanSeconds(totalSeconds) {
    const seconds = Math.max(0, Number(totalSeconds) || 0);
    if (seconds === 0) return "0 秒";
    if (seconds < 120) return seconds + " 秒";
    if (seconds % 3600 === 0) return seconds / 3600 + " 小时";
    if (seconds % 60 === 0) return seconds / 60 + " 分钟";
    return seconds + " 秒";
  }

  function clampPercent(value) {
    const number = Number(value);
    if (!Number.isFinite(number)) return 0;
    return Math.min(100, Math.max(0, Math.round(number * 100) / 100));
  }

  function formatPercent(value) {
    const number = clampPercent(value);
    return Number.isInteger(number) ? String(number) : String(number);
  }

  function renderWindow(win) {
    const wrap = el("div", "window");
    const top = el("div", "window-top");
    const label = win && win.label !== undefined && win.label !== null ? String(win.label) : "配额";
    top.appendChild(el("span", "window-label", label));

    const unlimited = label.trim().toLowerCase() === "unlimited quota";
    if (unlimited) {
      top.appendChild(el("span", "badge badge-neutral", "不限额"));
      wrap.appendChild(top);
      wrap.appendChild(el("p", "window-meta muted", "上游没有为该密钥设置额度上限。"));
      return wrap;
    }

    const percent = clampPercent(win ? win.usedPercent : 0);
    const used = el("span", "used");
    used.appendChild(el("strong", null, formatPercent(percent)));
    used.appendChild(document.createTextNode("% 已用"));
    top.appendChild(used);
    wrap.appendChild(top);

    const bar = document.createElement("progress");
    bar.className = "bar " + (percent >= 90 ? "hot" : percent >= 75 ? "warm" : "ok");
    bar.max = 100;
    bar.value = percent;
    bar.setAttribute("aria-label", label + " 已用 " + formatPercent(percent) + "%");
    wrap.appendChild(bar);

    const meta = el("div", "window-meta");
    meta.appendChild(el("span", null, "剩余 " + formatPercent(100 - percent) + "%"));
    const resetDate = parseDate(win ? win.resetsAt : null);
    if (resetDate) {
      const reset = el("span", "reset", "重置 " + formatTime(resetDate) + " · " + formatRelative(resetDate));
      reset.title = resetDate.toLocaleString();
      meta.appendChild(reset);
    } else {
      meta.appendChild(el("span", null, "未提供重置时间"));
    }
    wrap.appendChild(meta);
    return wrap;
  }

  function renderAccountCard(source, account) {
    const card = el("article", "card" + (source.stale ? " is-stale" : ""));

    const head = el("div", "card-head");
    const title = el("div", "card-title");
    const sourceLine = el("div", "source-line");
    sourceLine.appendChild(el("span", "source-name", source.name));
    sourceLine.appendChild(el("span", "type-chip", TYPE_LABELS[source.type] || source.type));
    title.appendChild(sourceLine);
    title.appendChild(el("h3", "account-label", account.label));
    head.appendChild(title);
    if (source.stale) head.appendChild(el("span", "badge badge-warn", "缓存数据"));
    card.appendChild(head);

    const windows = el("div", "windows");
    for (const win of account.windows || []) windows.appendChild(renderWindow(win));
    card.appendChild(windows);

    if (source.stale && source.lastSuccessAt) {
      card.appendChild(
        el("p", "card-footnote", "上游刷新失败，当前展示 " + formatTime(source.lastSuccessAt, true) + " 的成功读数。"),
      );
    }
    return card;
  }

  function renderAccounts(sources) {
    const pairs = [];
    let hasStale = false;
    for (const source of sources) {
      if (source.stale) hasStale = true;
      for (const account of source.accounts || []) pairs.push({ source, account });
    }
    els.accounts.replaceChildren();
    for (const pair of pairs) els.accounts.appendChild(renderAccountCard(pair.source, pair.account));
    els.emptyState.hidden = pairs.length > 0;
    els.staleNote.hidden = !hasStale;
    if (hasStale) {
      els.staleNote.textContent = "包含过期缓存";
    }
  }

  function renderSources(sources) {
    els.sourcesBody.replaceChildren();
    for (const source of sources) {
      const row = el("tr");

      const nameCell = el("td");
      nameCell.appendChild(el("div", "source-name", source.name));
      nameCell.appendChild(el("div", "type-chip", TYPE_LABELS[source.type] || source.type));
      row.appendChild(nameCell);

      const statusCell = el("td");
      if (source.ok) {
        statusCell.appendChild(el("span", "badge badge-ok", "正常"));
      } else if (source.stale) {
        statusCell.appendChild(el("span", "badge badge-warn", "失败 · 展示缓存"));
      } else if (source.expired) {
        statusCell.appendChild(el("span", "badge badge-danger", "失败 · 缓存已过期"));
      } else {
        statusCell.appendChild(el("span", "badge badge-danger", "失败"));
      }
      if (!source.ok && source.errorCount > 1) {
        statusCell.appendChild(el("div", "cell-sub muted", "连续失败 " + source.errorCount + " 次"));
      }
      row.appendChild(statusCell);

      const timeCell = el("td");
      timeCell.appendChild(el("div", null, source.lastSuccessAt ? formatTime(source.lastSuccessAt, true) : "从未成功"));
      if (source.lastAttemptAt) {
        timeCell.appendChild(el("div", "cell-sub muted", "最近尝试 " + formatTime(source.lastAttemptAt, true)));
      }
      row.appendChild(timeCell);

      const duration = Number.isFinite(source.durationMs) ? Math.max(0, Math.round(source.durationMs)) : 0;
      row.appendChild(el("td", "nowrap", duration + " ms"));

      const errorCell = el("td", "error-cell");
      if (source.lastError) {
        errorCell.textContent = source.lastError;
        errorCell.title = source.lastError;
      } else {
        errorCell.textContent = "—";
        errorCell.className = "error-cell muted";
      }
      row.appendChild(errorCell);

      els.sourcesBody.appendChild(row);
    }
  }

  function render(data) {
    const sources = Array.isArray(data.sources) ? data.sources : [];
    let accountCount = 0;
    let onlineCount = 0;
    for (const source of sources) {
      accountCount += (source.accounts || []).length;
      if (source.ok) onlineCount += 1;
    }

    els.summary.hidden = false;
    els.statAccounts.textContent = String(accountCount);
    els.statSources.textContent = onlineCount + " / " + sources.length;
    els.statRefresh.textContent = "每 " + humanSeconds(data.refreshIntervalSeconds);
    els.statStale.textContent = Number(data.maxStaleSeconds) === 0 ? "永不过期" : "最多 " + humanSeconds(data.maxStaleSeconds);
    els.updatedAt.textContent = data.generatedAt ? "更新于 " + formatTime(data.generatedAt, true) : "";

    renderAccounts(sources);
    renderSources(sources);

    const version = data.version || "dev";
    const parts = ["t3-usage-hub " + version];
    if (data.commit && data.commit !== "unknown") parts.push(data.commit.slice(0, 7));
    if (data.buildDate && data.buildDate !== "unknown") parts.push("构建于 " + data.buildDate);
    els.buildInfo.textContent = parts.join(" · ");
    els.buildInfo.title = [data.version, data.commit, data.buildDate].filter(Boolean).join(" / ");
  }

  async function fetchStatus() {
    if (inFlight) return "busy";
    inFlight = true;
    try {
      const response = await fetch("/api/status", { headers: authHeaders(), cache: "no-store" });
      if (response.status === 401) {
        setPill("pill-warn", "需要令牌");
        els.updatedAt.textContent = "";
        showAuth(true, token ? "令牌无效或已失效，请重新输入。" : "");
        return "auth";
      }
      if (!response.ok) throw new Error("HTTP " + response.status);
      const data = await response.json();
      hideError();
      showAuth(false, "");
      render(data);
      setPill("pill-ok", "运行中");
      return "ok";
    } catch (error) {
      setPill("pill-error", "连接失败");
      const detail = error && error.message ? error.message : "未知错误";
      showError("无法读取服务状态：" + detail + "。服务可能正在重启，稍后会自动重试。");
      return "error";
    } finally {
      inFlight = false;
    }
  }

  async function copyEndpoint() {
    const text = els.endpointUrl.textContent || "";
    let copied = false;
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(text);
        copied = true;
      }
    } catch (_error) {
      copied = false;
    }
    if (!copied) {
      const helper = document.createElement("textarea");
      helper.value = text;
      helper.setAttribute("readonly", "");
      helper.className = "clipboard-helper";
      document.body.appendChild(helper);
      helper.select();
      try {
        copied = document.execCommand("copy");
      } catch (_error) {
        copied = false;
      }
      document.body.removeChild(helper);
    }
    els.copyEndpoint.textContent = copied ? "已复制" : "复制失败";
    window.setTimeout(() => {
      els.copyEndpoint.textContent = "复制端点";
    }, 1600);
  }

  function init() {
    els.endpointUrl.textContent = window.location.origin + "/v1/quota";

    els.authForm.addEventListener("submit", async (event) => {
      event.preventDefault();
      const value = els.tokenInput.value.trim();
      if (!value) {
        showAuth(true, "请输入 Bearer 令牌。");
        return;
      }
      token = value;
      sessionStorage.setItem(TOKEN_KEY, token);
      els.tokenInput.value = "";
      const result = await fetchStatus();
      if (result === "ok") els.tokenInput.blur();
    });

    els.tokenInput.addEventListener("input", () => {
      els.authError.hidden = true;
      els.authError.textContent = "";
    });

    els.copyEndpoint.addEventListener("click", copyEndpoint);

    window.setInterval(fetchStatus, REFRESH_MS);
    document.addEventListener("visibilitychange", () => {
      if (!document.hidden) fetchStatus();
    });

    fetchStatus();
  }

  init();
})();
