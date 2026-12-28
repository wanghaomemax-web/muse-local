"use strict";

(() => {
  const $ = (id) => document.getElementById(id);
  const hidden = (element, value) => element.classList.toggle("hidden", value);
  const STORE_KEY = "muse-local-key";
  const STORE_CHAT = "muse-local-chat";
  let apiKey = "";
  let messages = [];
  let attachments = [];
  let mode = "chat";
  const drafts = { chat: "", image: "", video: "" };
  let galleryGeneration = 0;
  let authMode = "otp";
  let currentStatus = null;
  let currentJob = "";
  let completedJob = "";
  let requestController = null;
  let pollTimer = null;
  let polling = false;
  let toastTimer = null;
  let loginSubmitting = false;
  let loginCanceling = false;
  const mediaURLs = new Set();
  const galleryURLs = new Set();

  function getStored(key) {
    try { return sessionStorage.getItem(key); } catch { return null; }
  }
  function setStored(key, value) {
    try { sessionStorage.setItem(key, value); } catch { /* Storage is optional. */ }
  }
  function removeStored(key) {
    try { sessionStorage.removeItem(key); } catch { /* Storage is optional. */ }
  }
  function toast(message) {
    $("toast").textContent = message;
    hidden($("toast"), false);
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => hidden($("toast"), true), 4200);
  }
  function setError(id, message) {
    $(id).textContent = message || "";
    hidden($(id), !message);
  }
  function showNotice(message) {
    $("notice").textContent = message || "";
    hidden($("notice"), !message);
  }
  function errorText(error) {
    return error instanceof Error ? error.message : "请求未完成，请稍后检查服务状态。";
  }
  function showKeyDialog(message) {
    if (!$("key-dialog").open) $("key-dialog").showModal();
    if (message) setError("key-error", message);
    $("connection-label").textContent = "需要本地密钥";
    $("connection-dot").className = "status-dot error";
  }
  function parseError(payload, fallback) {
    if (typeof payload?.error === "string") return payload.error;
    if (typeof payload?.error?.message === "string") return payload.error.message;
    if (typeof payload?.message === "string") return payload.message;
    return fallback;
  }
  async function api(path, options = {}) {
    if (!apiKey) throw new Error("请先连接本机工作台。");
    const headers = new Headers(options.headers || {});
    headers.set("Authorization", `Bearer ${apiKey}`);
    if (options.body && !headers.has("Content-Type")) headers.set("Content-Type", "application/json");
    const response = await fetch(path, { ...options, headers, cache: "no-store", credentials: "omit", redirect: "error" });
    if (!response.ok) {
      let payload;
      try { payload = await response.json(); } catch { /* Use a safe generic message. */ }
      const message = parseError(payload, `请求失败（HTTP ${response.status}）`);
      if (response.status === 401 && payload?.error?.type === "local_access_error") showKeyDialog(message);
      throw new Error(message);
    }
    return response;
  }
  async function apiJSON(path, data) {
    const response = await api(path, data === undefined ? {} : { method: "POST", body: JSON.stringify(data) });
    if (response.status === 204) return {};
    return response.json();
  }

  function showView(view) {
    const titles = { chat: "开始对话", accounts: "账号池", settings: "客户端接入" };
    if (!titles[view]) return;
    for (const name of Object.keys(titles)) hidden($("view-" + name), name !== view);
    for (const button of document.querySelectorAll("[data-view]")) button.classList.toggle("active", button.dataset.view === view);
    $("current-title").textContent = titles[view];
    if (view === "settings" && apiKey) loadConfig();
    if (view === "chat") scrollChat();
  }
  function setMode(next) {
    if (requestController) return;
    if (!["chat", "image", "video"].includes(next)) return;
    drafts[mode] = $("prompt").value;
    mode = next;
    $("prompt").value = drafts[mode];
    $("mode-chat").classList.toggle("selected", mode === "chat");
    $("mode-image").classList.toggle("selected", mode === "image");
    $("mode-video").classList.toggle("selected", mode === "video");
    hidden($("chat-scroll"), mode !== "chat");
    hidden($("gallery-scroll"), mode === "chat");
    hidden($("cloud-browser-note"), mode !== "chat");
    hidden($("clear-chat"), mode !== "chat");
    hidden($("attachments"), mode !== "chat" || !attachments.length);
    $("composer-model").textContent = mode === "image" ? "Muse Image · 图片生成" : mode === "video" ? "Muse Video · 视频生成" : "Muse · 自动选择可用账号";
    $("prompt").placeholder = mode === "image" ? "描述你想生成的图片…" : mode === "video" ? "描述视频内容、时长和画面比例…" : "给 Muse 一条消息…";
    $("attach-button").disabled = mode !== "chat";
    $("composer-help").textContent = mode !== "chat"
      ? "生成可能需要几分钟 · 作品保存在本机媒体库 · 不会加入文字对话记录"
      : "Enter 发送 · Shift + Enter 换行 · 结果可能有误，请核对重要信息";
    hidden($("generation-status"), true);
    if (mode === "chat") renderHistory(); else loadGallery();
  }

  const stageLabels = {
    initializing: "正在初始化登录",
    checking_account: "正在检查账号登录方式",
    encrypting_password: "正在准备密码确认",
    confirming_password: "正在向 Muse 确认密码",
    sending_otp: "正在发送邮件验证码",
    waiting_otp: "等待输入邮件验证码",
    confirming: "正在确认登录",
    verifying: "正在验证账号会话",
    completed: "账号已添加",
    done: "账号已添加",
    success: "账号已添加",
    manual_intervention: "需要在 Muse 官网完成额外验证",
    failed: "登录未完成",
    canceled: "登录已取消",
    cancelled: "登录已取消"
  };
  function stageLabel(stage) { return stageLabels[stage] || "正在处理登录"; }
  function statusLabel(account) {
    if (account.enabled === false) return ["已停用", "disabled"];
    const status = String(account.status || "ready").toLowerCase();
    if (["ready", "available", "healthy", "active", "ok"].includes(status)) return ["可用", ""];
    if (status.includes("auth") || status.includes("login")) return ["需要重新登录", "unavailable"];
    if (status.includes("quota")) return ["额度不足", "unavailable"];
    if (status.includes("rate") || status.includes("cooldown")) return ["冷却中", "unavailable"];
    if (status.includes("disable")) return ["已停用", "disabled"];
    if (status.includes("busy")) return ["使用中", ""];
    return ["暂不可用", "unavailable"];
  }
  function cooldownText(value) {
    if (!value) return "";
    const date = new Date(typeof value === "number" ? (value < 1e12 ? value * 1000 : value) : value);
    if (Number.isNaN(date.valueOf()) || date.valueOf() <= Date.now()) return "";
    return "预计 " + date.toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit" }) + " 后重新尝试";
  }
  function accountActionButton(text, className, callback) {
    const button = document.createElement("button");
    button.type = "button";
    button.className = className;
    button.textContent = text;
    button.addEventListener("click", callback);
    return button;
  }
  function formatQuotaTokens(value) {
    if (typeof value !== "number" || !Number.isFinite(value) || value < 0) return "未提供";
    const unit = value >= 1e8 ? "亿" : value >= 1e4 ? "万" : "";
    const scaled = value / (unit === "亿" ? 1e8 : unit === "万" ? 1e4 : 1);
    return scaled.toLocaleString("zh-CN", { maximumFractionDigits: 2 }) + unit + " tokens";
  }
  function quotaTime(value) {
    const date = new Date(value);
    if (!value || Number.isNaN(date.valueOf())) return "未提供";
    return date.toLocaleString("zh-CN", { timeZone: "Asia/Shanghai", year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false });
  }
  function quotaMetric(label, value, detail) {
    const box = document.createElement("div");
    box.className = "quota-metric";
    const title = document.createElement("span"); title.className = "quota-label"; title.textContent = label;
    const amount = document.createElement("strong"); amount.textContent = value;
    const note = document.createElement("small"); note.textContent = detail;
    box.append(title, amount, note);
    return box;
  }
  function renderAccountUsage(account) {
    const panel = document.createElement("div"); panel.className = "account-usage";
    const usage = account.usage;
    const weekly = usage?.weekly;
    const extra = usage?.extra;
    const remaining = typeof weekly?.remaining_percent === "number" ? `${weekly.remaining_percent.toLocaleString("zh-CN", { maximumFractionDigits: 2 })}%` : weekly?.state === "UNLIMITED" ? "不限量" : "未提供";
    const weeklyNote = typeof weekly?.used_percent === "number" ? `已用 ${weekly.used_percent}% · 官网未提供 token 总量` : "读取官网额度，不使用本地估算";
    const extraValue = extra?.remaining_tokens != null ? (extra.tokens_are_rounded ? "约 " : "") + formatQuotaTokens(extra.remaining_tokens) : "未提供";
    const extraNote = typeof extra?.used_percent === "number" ? `已用 ${extra.used_percent}% · 邀请奖励等合并余额` : "邀请奖励等合并余额，未区分来源";
    panel.append(
      quotaMetric("每周免费额度剩余", remaining, weeklyNote),
      quotaMetric("下次重置 · 北京时间", quotaTime(weekly?.resets_at), "以 Muse 返回时间为准"),
      quotaMetric("额外额度剩余 · 含邀请奖励", extraValue, extraNote)
    );
    const footer = document.createElement("div"); footer.className = "quota-footer";
    const note = document.createElement("span");
    note.textContent = usage?.updated_at ? `${usage.plan || "Muse"} · 更新于 ${quotaTime(usage.updated_at)}${usage.error ? " · " + usage.error : ""}` : usage?.error || "正在等待读取官网额度…";
    if (usage?.error) note.className = "quota-error";
    const refresh = accountActionButton("刷新额度", "small-button", async () => {
      refresh.disabled = true;
      try { await apiJSON("/api/accounts/usage/refresh", { account_id: account.id }); toast("已安排刷新额度，聊天或登录完成后自动读取。"); await pollStatus(); }
      catch (error) { toast(errorText(error)); }
      finally { refresh.disabled = false; }
    });
    footer.append(note, refresh); panel.append(footer);
    if (extra?.official_label) panel.title = "Muse 官网显示 · " + extra.official_label;
    return panel;
  }
  function renderAccounts(accounts) {
    const list = $("account-list");
    list.replaceChildren();
    $("nav-account-count").textContent = String(accounts.length);
    $("total-accounts").textContent = String(accounts.length);
    $("ready-accounts").textContent = String(accounts.filter((account) => !statusLabel(account)[1]).length);
    hidden($("accounts-empty"), accounts.length > 0);
    for (const account of accounts) {
      const card = document.createElement("article");
      card.className = "account-card";
      const symbol = document.createElement("div");
      symbol.className = "account-symbol";
      symbol.textContent = String(account.email || "M").slice(0, 1).toUpperCase();
      const detail = document.createElement("div");
      detail.className = "account-detail";
      const email = document.createElement("div");
      email.className = "account-email";
      email.textContent = account.email || "Muse 账号";
      const id = document.createElement("div");
      id.className = "account-id";
      id.textContent = "ID " + String(account.id).slice(0, 12);
      detail.append(email, id);
      const cooldown = cooldownText(account.cooldown_until);
      if (account.last_error || cooldown) {
        const warning = document.createElement("div");
        warning.className = "account-error";
        warning.textContent = [account.last_error, cooldown].filter(Boolean).join(" · ");
        detail.append(warning);
      }
      const actions = document.createElement("div");
      actions.className = "account-actions";
      const [label, stateClass] = statusLabel(account);
      const badge = document.createElement("span");
      badge.className = "account-status " + stateClass;
      badge.textContent = label;
      const toggle = accountActionButton(account.enabled === false ? "启用" : "停用", "small-button", async () => {
        toggle.disabled = true;
        try { await apiJSON("/api/accounts/update", { account_id: account.id, enabled: account.enabled === false }); await pollStatus(); }
        catch (error) { toast(errorText(error)); }
        finally { toggle.disabled = false; }
      });
      const remove = accountActionButton("移除", "small-button danger-text", async () => {
        if (!window.confirm(`移除 ${account.email || "此账号"} 的本地会话？账号本身不会被注销。`)) return;
        remove.disabled = true;
        try { await apiJSON("/api/accounts/remove", { account_id: account.id }); await pollStatus(); toast("账号已从本机账号池移除。"); }
        catch (error) { toast(errorText(error)); }
        finally { remove.disabled = false; }
      });
      actions.append(badge, toggle, remove);
      const identity = document.createElement("div"); identity.className = "account-identity";
      identity.append(symbol, detail, actions);
      card.append(identity, renderAccountUsage(account));
      list.append(card);
    }
  }
  function renderLoginStatus(login) {
    const box = $("login-progress");
    box.replaceChildren();
    const pending = login && !login.done;
    hidden(box, !pending);
    hidden($("login-cancel"), !pending);
    $("login-cancel").disabled = loginCanceling;
    if (!login) return;
    if (login.id) currentJob = login.id;
    if (pending) {
      box.append(document.createTextNode(stageLabel(login.stage)));
      if (login.stage === "waiting_otp") {
        box.append(accountActionButton("输入验证码", "text-button", () => openAccountDialog(true)));
        if ($("account-dialog").open) showOTPForm();
      }
      const cancel = accountActionButton("取消本次登录", "text-button danger-text", cancelLogin);
      cancel.disabled = loginCanceling;
      box.append(cancel);
      $("login-hint").textContent = stageLabel(login.stage);
      $("login-submit").disabled = true;
    } else {
      $("login-submit").disabled = false;
      if (login.id && login.id !== completedJob) {
        completedJob = login.id;
        if (login.error) {
          setError("login-error", login.error);
          setError("otp-error", login.error);
          $("login-hint").textContent = "如果账号要求额外验证，请先在 Muse 官网完成。";
          if ($("account-dialog").open) {
            hidden($("login-form"), false);
            hidden($("otp-form"), true);
          }
          toast(login.error);
        } else {
          $("account-dialog").close();
          clearLoginSecrets();
          toast("账号已加入账号池。");
        }
      }
    }
  }
  async function pollStatus() {
    if (polling || !apiKey) return;
    clearTimeout(pollTimer);
    polling = true;
    try {
      currentStatus = await apiJSON("/api/status");
      const accounts = Array.isArray(currentStatus.accounts) ? currentStatus.accounts : [];
      renderAccounts(accounts);
      renderLoginStatus(currentStatus.login);
      $("connection-dot").className = "status-dot " + (currentStatus.busy ? "busy" : (currentStatus.connected ? "ready" : ""));
      $("connection-label").textContent = currentStatus.busy ? "正在处理请求" : (accounts.length ? `${accounts.length} 个账号已载入` : "尚未添加账号");
      $("storage-warning").textContent = currentStatus.storage_warning || "";
      hidden($("storage-warning"), !currentStatus.storage_warning);
      if (!requestController) showNotice("");
    } catch (error) {
      $("connection-dot").className = "status-dot error";
      $("connection-label").textContent = "连接异常";
      if (!$("key-dialog").open) showNotice("无法获取服务状态，请确认本机程序仍在运行。");
    } finally {
      polling = false;
      pollTimer = setTimeout(pollStatus, currentStatus?.login && !currentStatus.login.done ? 1200 : 4000);
    }
  }
  async function loadConfig() {
    try {
      const config = await apiJSON("/api/config");
      $("base-url").value = config.base_url || `${location.origin}/v1`;
      $("api-key").value = config.api_key || apiKey;
      $("proxy-info").textContent = config.proxy || "跟随系统环境";
      $("data-dir-info").textContent = config.data_dir || "本地 data 目录";
      if (config.version) $("app-version").textContent = config.version;
    } catch (error) { if (!$("key-dialog").open) toast(errorText(error)); }
  }

  function clearLoginSecrets() {
    $("login-password").value = "";
    $("login-cookie").value = "";
    $("otp-code").value = "";
  }
  function selectAuth(next) {
    authMode = next;
    for (const button of document.querySelectorAll("[data-auth]")) button.classList.toggle("selected", button.dataset.auth === next);
    hidden($("email-field"), next === "cookie");
    hidden($("password-field"), next !== "password");
    hidden($("cookie-field"), next !== "cookie");
    $("login-email").required = next !== "cookie";
    $("login-password").required = next === "password";
    $("login-cookie").required = next === "cookie";
    $("login-submit").textContent = next === "otp" ? "发送验证码" : (next === "password" ? "登录并添加" : "验证并添加");
    hidden($("login-form"), false);
    hidden($("otp-form"), true);
    clearLoginSecrets();
    setError("login-error", "");
    setError("otp-error", "");
  }
  function showOTPForm() {
    hidden($("login-form"), true);
    hidden($("otp-form"), false);
    $("otp-submit").disabled = false;
    $("otp-submit").textContent = "确认并添加";
    $("login-hint").textContent = "请查看此账号的收件箱。验证码会在本次登录后立即丢弃。";
  }
  function openAccountDialog(resume = false) {
    if (!apiKey) { showKeyDialog(); return; }
    if (!$("account-dialog").open) $("account-dialog").showModal();
    if (currentStatus?.login && !currentStatus.login.done) {
      if (currentStatus.login.stage === "waiting_otp") showOTPForm();
      else $("login-hint").textContent = stageLabel(currentStatus.login.stage);
    } else if (!resume) {
      selectAuth("otp");
      $("login-submit").disabled = false;
      $("login-hint").textContent = "如果账号要求额外验证，请先在 Muse 官网完成。";
    }
  }
  async function submitLogin(event) {
    event.preventDefault();
    if (loginSubmitting) return;
    loginSubmitting = true;
    $("login-submit").disabled = true;
    setError("login-error", "");
    const body = authMode === "cookie"
      ? { cookie: $("login-cookie").value.trim() }
      : { email: $("login-email").value.trim(), method: authMode, password: authMode === "password" ? $("login-password").value : "" };
    try {
      const result = await apiJSON(authMode === "cookie" ? "/api/login/cookie" : "/api/login", body);
      clearLoginSecrets();
      if (result.id) currentJob = result.id;
      if (result.stage === "waiting_otp") showOTPForm();
      else if (authMode === "cookie" && !result.id) { $("account-dialog").close(); toast("账号已加入账号池。"); }
      else $("login-hint").textContent = "正在登录，可以暂时关闭此窗口。";
      await pollStatus();
    } catch (error) { setError("login-error", errorText(error)); $("login-submit").disabled = false; }
    finally { loginSubmitting = false; }
  }
  async function submitOTP(event) {
    event.preventDefault();
    const code = $("otp-code").value.trim();
    if (!/^[0-9]{4,16}$/.test(code)) { setError("otp-error", "请输入 4 至 16 位数字验证码。"); return; }
    if (!currentJob) { setError("otp-error", "登录任务已失效，请重新发起登录。"); return; }
    $("otp-submit").disabled = true;
    setError("otp-error", "");
    try {
      await apiJSON("/api/login/otp", { job_id: currentJob, code });
      $("otp-code").value = "";
      $("otp-submit").textContent = "正在确认…";
      $("login-hint").textContent = "正在确认登录，请稍候。";
      await pollStatus();
    } catch (error) { setError("otp-error", errorText(error)); $("otp-submit").disabled = false; }
  }
  async function cancelLogin() {
    if (!currentJob || loginCanceling) return;
    loginCanceling = true;
    $("login-cancel").disabled = true;
    const jobID = currentJob;
    try {
      await apiJSON("/api/login/cancel", { job_id: jobID });
      completedJob = jobID;
      clearLoginSecrets();
      selectAuth("otp");
      $("login-submit").disabled = false;
      $("login-hint").textContent = "本次登录已取消，已有账号保持不变。";
      hidden($("login-cancel"), true);
      $("account-dialog").close();
      toast("本次登录已取消，已有账号保持不变。");
    } catch (error) { toast(errorText(error)); }
    finally {
      loginCanceling = false;
      $("login-cancel").disabled = false;
      await pollStatus();
    }
  }

  function scrollChat() {
    requestAnimationFrame(() => { if (mode === "chat") $("chat-scroll").scrollTop = $("chat-scroll").scrollHeight; });
  }
  function textContentOf(content) {
    if (typeof content === "string") return content;
    if (Array.isArray(content)) return content.filter((part) => part.type === "text").map((part) => part.text || "").join("\n");
    return "";
  }
  function saveHistory() {
    const safeMessages = messages.slice(-50).map((message) => ({
      role: message.role,
      content: textContentOf(message.content) + (Array.isArray(message.content) && message.content.some((part) => part.type === "image_url") ? "\n[本轮附有参考图片，刷新页面后未保留图片]" : "")
    }));
    setStored(STORE_CHAT, JSON.stringify(safeMessages));
  }
  function revokeMedia() {
    for (const url of mediaURLs) URL.revokeObjectURL(url);
    mediaURLs.clear();
    galleryURLs.clear();
  }
  function addMessage(role, content = "", options = {}) {
    hidden($("welcome"), true);
    const article = document.createElement("article");
    article.className = "message " + role + (options.pending ? " pending" : "");
    const meta = document.createElement("div");
    meta.className = "message-meta";
    const avatar = document.createElement("span");
    avatar.className = "avatar";
    avatar.textContent = role === "user" ? "我" : (role === "error" ? "!" : "m");
    const name = document.createElement("span");
    name.textContent = role === "user" ? "你" : (role === "error" ? "请求提示" : "Muse");
    meta.append(avatar, name);
    const body = document.createElement("div");
    body.className = "message-body";
    body.textContent = textContentOf(content);
    article.append(meta, body);
    if (Array.isArray(content)) {
      for (const part of content) {
        if (part.type === "image_url" && /^data:image\/(png|jpeg|webp|gif);base64,/i.test(part.image_url?.url || "")) {
          const image = document.createElement("img");
          image.className = "ref-thumbnail";
          image.src = part.image_url.url;
          image.alt = "本轮参考图片";
          body.append(image);
        }
      }
    }
    $("messages").append(article);
    scrollChat();
    return { article, body };
  }
  async function appendMedia(parent, rawPath, name, expectedKind) {
    let mediaPath;
    try {
      const target = new URL(rawPath, location.origin);
      if (target.origin !== location.origin || !/^\/media\/[^/]+$/.test(target.pathname) || target.search || target.hash) return;
      mediaPath = target.pathname;
    } catch { return; }
    try {
      const response = await api(mediaPath);
      const blob = await response.blob();
      if (expectedKind && !blob.type.startsWith(expectedKind + "/")) return false;
      const url = URL.createObjectURL(blob);
      mediaURLs.add(url);
      if (expectedKind) galleryURLs.add(url);
      let element;
      if (blob.type.startsWith("image/")) {
        element = document.createElement("img");
        element.className = "message-image";
        element.alt = name || "Muse 生成的图片";
        element.loading = "lazy";
      } else if (blob.type.startsWith("video/")) {
        element = document.createElement("video");
        element.className = "message-image";
        element.controls = true;
        element.preload = "metadata";
      }
      if (element) { element.src = url; parent.append(element); }
      const link = document.createElement("a");
      link.className = "media-download";
      link.href = url;
      link.download = name || decodeURIComponent(mediaPath.split("/").pop());
      link.textContent = "下载生成文件 ↗";
      parent.append(link);
      scrollChat();
      return true;
    } catch { return false; }
  }
  async function loadGallery() {
    if (mode === "chat" || !apiKey) return;
    const kind = mode;
    const generation = ++galleryGeneration;
    for (const url of galleryURLs) { URL.revokeObjectURL(url); mediaURLs.delete(url); }
    galleryURLs.clear();
    $("gallery-title").textContent = kind === "image" ? "生成的图片" : "生成的视频";
    $("gallery-description").textContent = kind === "image" ? "只展示本机已保存的图片，包含对话中生成的图片。" : "只展示本机已保存的视频，包含对话中生成的视频。";
    $("gallery-grid").replaceChildren();
    $("gallery-empty").textContent = "正在读取作品…";
    hidden($("gallery-empty"), false);
    try {
      const payload = await apiJSON("/api/library?kind=" + kind);
      if (generation !== galleryGeneration || mode !== kind) return;
      const items = Array.isArray(payload.data) ? payload.data.filter((item) => item.kind === kind) : [];
      hidden($("gallery-empty"), items.length > 0);
      $("gallery-empty").textContent = kind === "image" ? "还没有图片，在下方输入描述开始生成。" : "还没有视频，在下方输入描述开始生成。";
      for (const item of items) {
        const card = document.createElement("article"); card.className = "gallery-card";
        const preview = document.createElement("div"); preview.className = "gallery-preview";
        const caption = document.createElement("div"); caption.className = "gallery-caption";
        caption.textContent = (kind === "image" ? "图片" : "视频") + " · " + new Date(item.created_at).toLocaleString("zh-CN");
        card.append(preview, caption); $("gallery-grid").append(card);
        appendMedia(preview, item.url, item.filename, kind).then((shown) => {
          if (!shown) { const note = document.createElement("span"); note.textContent = "文件暂时无法预览，请稍后刷新。"; preview.append(note); }
        });
      }
    } catch (error) {
      if (generation !== galleryGeneration || mode !== kind) return;
      $("gallery-empty").textContent = errorText(error);
    }
  }
  function renderMediaLinks(parent, content) {
    const found = new Set();
    const pattern = /\[([^\]]*)\]\(([^\s)]+)\)/g;
    for (const match of content.matchAll(pattern)) {
      if (found.has(match[2])) continue;
      found.add(match[2]);
      appendMedia(parent, match[2], match[1]);
    }
  }
  function renderHistory() {
    $("messages").replaceChildren();
    revokeMedia();
    hidden($("welcome"), messages.length > 0);
    for (const message of messages) {
      const node = addMessage(message.role, message.content);
      if (message.role === "assistant") renderMediaLinks(node.body, textContentOf(message.content));
    }
  }
  function setRequestBusy(busy) {
    $("send-button").disabled = busy;
    $("prompt").disabled = busy;
    $("attach-button").disabled = busy || mode !== "chat";
    $("mode-chat").disabled = busy;
    $("mode-image").disabled = busy;
    $("mode-video").disabled = busy;
    $("clear-chat").disabled = busy;
    hidden($("stop-button"), !busy);
  }
  async function readSSE(response, onDelta) {
    if (!response.body) throw new Error("浏览器无法读取流式响应。");
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    let doneSeen = false;
    function processBlock(block) {
      const data = block.split("\n").filter((line) => line.startsWith("data:")).map((line) => line.slice(5).trimStart()).join("\n");
      if (!data) return;
      if (data.trim() === "[DONE]") { doneSeen = true; return; }
      let event;
      try { event = JSON.parse(data); } catch { throw new Error("流式响应格式异常。"); }
      if (event.error) throw new Error(parseError(event, "上游请求未完成。"));
      const delta = event.choices?.[0]?.delta?.content;
      if (typeof delta === "string") onDelta(delta);
    }
    try {
      while (true) {
        const result = await reader.read();
        buffer = (buffer + decoder.decode(result.value, { stream: !result.done })).replace(/\r\n/g, "\n");
        let boundary;
        while ((boundary = buffer.indexOf("\n\n")) >= 0) {
          const block = buffer.slice(0, boundary);
          buffer = buffer.slice(boundary + 2);
          processBlock(block);
        }
        if (doneSeen) break;
        if (result.done) {
          if (buffer.trim()) processBlock(buffer);
          break;
        }
        if (buffer.length > 2 * 1024 * 1024) throw new Error("流式响应块过大。");
      }
      if (!doneSeen) throw new Error("连接提前结束。上游任务可能仍在执行，请先检查结果。");
    } finally {
      try { await reader.cancel(); } catch { /* The stream may already be closed. */ }
      reader.releaseLock();
    }
  }
  async function sendChat() {
    if (requestController) return;
    if (!apiKey) { showKeyDialog(); return; }
    const prompt = $("prompt").value.trim();
    if (!prompt) return;
    if (!currentStatus?.connected) { toast("请先添加或启用一个 Muse 账号。"); showView("accounts"); return; }
    const activeMode = mode;
    const content = activeMode === "chat" && attachments.length
      ? [{ type: "text", text: prompt }, ...attachments.map((attachment) => ({ type: "image_url", image_url: { url: attachment.data } }))]
      : prompt;
    let reply = null;
    if (activeMode === "chat") {
      addMessage("user", content);
      messages.push({ role: "user", content });
      attachments = [];
      renderAttachments();
      reply = addMessage("assistant", "", { pending: true });
    }
    $("prompt").value = "";
    drafts[activeMode] = "";
    let assistantText = "";
    const waitStarted = Date.now();
    let waitTimer;
    const setGenerationStatus = (text) => {
      $("generation-status").textContent = text;
      hidden($("generation-status"), !text);
    };
    const updateWaiting = () => {
      if (assistantText) return;
      const seconds = Math.floor((Date.now() - waitStarted) / 1000);
      if (reply) reply.body.textContent = `正在连接 Muse 并等待回复… ${seconds} 秒`;
      else setGenerationStatus(`正在生成${activeMode === "image" ? "图片" : "视频"}… 已等待 ${seconds} 秒`);
      waitTimer = setTimeout(updateWaiting, 1000);
    };
    requestController = new AbortController();
    setRequestBusy(true);
    showNotice("");
    updateWaiting();
    try {
      if (activeMode === "chat") {
        const response = await api("/v1/chat/completions", {
          method: "POST", signal: requestController.signal,
          body: JSON.stringify({ model: "muse", messages: messages.slice(-50), stream: true })
        });
        await readSSE(response, (delta) => {
          assistantText += delta;
          reply.body.textContent = assistantText;
          reply.article.classList.remove("pending");
          scrollChat();
        });
        if (!assistantText) reply.body.textContent = "本次回复没有文本内容。";
        renderMediaLinks(reply.body, assistantText);
      } else {
        const endpoint = activeMode === "image" ? "/v1/images/generations" : "/api/videos/generations";
        const body = activeMode === "image" ? { model: "muse-image", prompt, n: 1, response_format: "url" } : { prompt };
        const response = await api(endpoint, { method: "POST", signal: requestController.signal, body: JSON.stringify(body) });
        const payload = await response.json();
        if (!Array.isArray(payload.data) || !payload.data.length) throw new Error("上游没有返回可显示的生成文件。");
        clearTimeout(waitTimer);
        setGenerationStatus("生成完成，作品已加入本机媒体库。");
        await loadGallery();
      }
    } catch (error) {
      const message = error?.name === "AbortError"
        ? "已停止本地等待。上游任务和计费可能继续，请检查后再决定是否重新发送。"
        : errorText(error);
      clearTimeout(waitTimer);
      if (activeMode === "chat") {
        if (!assistantText) reply.article.remove();
        addMessage("error", message);
      } else {
        setGenerationStatus(message);
      }
    } finally {
      clearTimeout(waitTimer);
      if (activeMode === "chat" && assistantText) messages.push({ role: "assistant", content: assistantText });
      if (messages.length > 50) messages = messages.slice(-50);
      saveHistory();
      if (reply) reply.article.classList.remove("pending");
      requestController = null;
      setRequestBusy(false);
      $("prompt").focus();
      scrollChat();
      pollStatus();
    }
  }


  function renderAttachments() {
    const box = $("attachments");
    box.replaceChildren();
    hidden(box, !attachments.length);
    attachments.forEach((attachment, index) => {
      const wrapper = document.createElement("div");
      wrapper.className = "attachment";
      const image = document.createElement("img");
      image.src = attachment.data;
      image.alt = attachment.name;
      const remove = document.createElement("button");
      remove.type = "button";
      remove.textContent = "×";
      remove.setAttribute("aria-label", "移除 " + attachment.name);
      remove.addEventListener("click", () => { if (!requestController) { attachments.splice(index, 1); renderAttachments(); } });
      wrapper.append(image, remove);
      box.append(wrapper);
    });
  }
  async function addAttachments(event) {
    const files = Array.from(event.target.files || []);
    event.target.value = "";
    if (requestController) return;
    if (attachments.length + files.length > 4) { toast("每轮最多添加 4 张参考图片。"); return; }
    const allSize = attachments.reduce((sum, file) => sum + file.size, 0) + files.reduce((sum, file) => sum + file.size, 0);
    if (allSize > 24 * 1024 * 1024) { toast("参考图片总大小不能超过 24 MiB。"); return; }
    for (const file of files) {
      if (!["image/png", "image/jpeg", "image/webp", "image/gif"].includes(file.type) || file.size > 10 * 1024 * 1024) {
        toast("请使用 PNG、JPEG、WebP 或 GIF，每张不超过 10 MiB。"); return;
      }
    }
    try {
      const items = await Promise.all(files.map(async (file) => ({
        name: file.name, size: file.size,
        data: await new Promise((resolve, reject) => {
          const reader = new FileReader();
          reader.onload = () => resolve(reader.result);
          reader.onerror = () => reject(new Error("无法读取参考图片。"));
          reader.readAsDataURL(file);
        })
      })));
      attachments.push(...items);
      renderAttachments();
    } catch (error) { toast(errorText(error)); }
  }

  for (const button of document.querySelectorAll("[data-view]")) button.addEventListener("click", () => showView(button.dataset.view));
  for (const button of document.querySelectorAll("[data-auth]")) button.addEventListener("click", () => selectAuth(button.dataset.auth));
  for (const button of document.querySelectorAll("[data-prompt]")) button.addEventListener("click", () => {
    setMode(button.dataset.image ? "image" : "chat");
    $("prompt").value = button.dataset.prompt;
    $("prompt").focus();
  });
  for (const button of document.querySelectorAll("[data-copy]")) button.addEventListener("click", async () => {
    const field = $(button.dataset.copy);
    try { await navigator.clipboard.writeText(field.value); toast("已复制。"); }
    catch { field.focus(); field.select(); toast("已选中，请按 Ctrl + C 复制。"); }
  });
  $("mode-chat").addEventListener("click", () => setMode("chat"));
  $("mode-image").addEventListener("click", () => setMode("image"));
  $("mode-video").addEventListener("click", () => setMode("video"));
  $("refresh-gallery").addEventListener("click", () => loadGallery());
  $("connection-button").addEventListener("click", () => apiKey ? showView("accounts") : showKeyDialog());
  $("add-account").addEventListener("click", () => openAccountDialog());
  $("empty-add-account").addEventListener("click", () => openAccountDialog());
  $("refresh-all-usage").addEventListener("click", async () => {
    const button = $("refresh-all-usage"); button.disabled = true;
    try { await apiJSON("/api/accounts/usage/refresh", {}); toast("已安排刷新全部账号额度。"); await pollStatus(); }
    catch (error) { toast(errorText(error)); }
    finally { button.disabled = false; }
  });
  $("close-account-dialog").addEventListener("click", () => { $("account-dialog").close(); clearLoginSecrets(); });
  $("account-dialog").addEventListener("cancel", clearLoginSecrets);
  $("key-dialog").addEventListener("cancel", (event) => event.preventDefault());
  $("login-form").addEventListener("submit", submitLogin);
  $("otp-form").addEventListener("submit", submitOTP);
  $("login-cancel").addEventListener("click", cancelLogin);
  $("attach-button").addEventListener("click", () => $("image-input").click());
  $("image-input").addEventListener("change", addAttachments);
  $("send-button").addEventListener("click", sendChat);
  $("stop-button").addEventListener("click", () => requestController?.abort());
  $("prompt").addEventListener("keydown", (event) => {
    if (event.key === "Enter" && !event.shiftKey && !event.isComposing) { event.preventDefault(); sendChat(); }
  });
  $("clear-chat").addEventListener("click", () => {
    if (requestController) return;
    messages = [];
    attachments = [];
    removeStored(STORE_CHAT);
    renderAttachments();
    renderHistory();
    $("prompt").focus();
    toast("已开始新对话。本操作不会删除 Muse 官网的历史记录。");
  });
  $("reveal-key").addEventListener("click", () => {
    const showing = $("api-key").type === "password";
    $("api-key").type = showing ? "text" : "password";
    $("reveal-key").textContent = showing ? "隐藏" : "显示";
  });
  $("forget-key").addEventListener("click", () => {
    if (!window.confirm("清除此页面保存的本地密钥？已添加的 Muse 账号不会移除。")) return;
    apiKey = "";
    removeStored(STORE_KEY);
    clearTimeout(pollTimer);
    $("api-key").value = "";
    showKeyDialog();
  });
  $("key-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    apiKey = $("local-key").value.trim();
    if (!apiKey) return;
    $("key-submit").disabled = true;
    setError("key-error", "");
    try {
      await apiJSON("/api/status");
      setStored(STORE_KEY, apiKey);
      $("local-key").value = "";
      $("key-dialog").close();
      await pollStatus();
      loadConfig();
    } catch (error) { setError("key-error", errorText(error)); }
    finally { $("key-submit").disabled = false; }
  });
  window.addEventListener("beforeunload", revokeMedia);
  try {
    const params = new URLSearchParams(location.hash.slice(1));
    apiKey = params.get("key") || getStored(STORE_KEY) || "";
    if (location.hash) history.replaceState(null, "", location.pathname + location.search);
    if (apiKey) setStored(STORE_KEY, apiKey);
    const stored = JSON.parse(getStored(STORE_CHAT) || "[]");
    if (Array.isArray(stored)) messages = stored.filter((message) => ["user", "assistant"].includes(message.role) && typeof message.content === "string").slice(-50);
  } catch { messages = []; }
  renderHistory();
  selectAuth("otp");
  if (apiKey) { pollStatus(); loadConfig(); }
  else showKeyDialog();
})();
