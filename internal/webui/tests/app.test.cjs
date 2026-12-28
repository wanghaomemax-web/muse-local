"use strict";

// These browser-behavior checks use Node's standard library and a small DOM stub.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "../assets/app.js"), "utf8");

class Element {
  constructor(tag = "div") {
    this.tagName = tag;
    this.children = [];
    this.events = new Map();
    this.classes = new Set();
    this.classList = {
      toggle: (name, force) => {
        const enabled = force === undefined ? !this.classes.has(name) : force;
        if (enabled) this.classes.add(name); else this.classes.delete(name);
      },
      add: (name) => this.classes.add(name),
      remove: (name) => this.classes.delete(name)
    };
    this.value = "";
    this.type = "text";
    this.open = false;
    this.disabled = false;
    this.dataset = {};
    this._text = "";
  }
  set textContent(value) { this._text = String(value); this.children = []; }
  get textContent() { return this._text + this.children.map((child) => typeof child === "string" ? child : child.textContent).join(""); }
  get childElementCount() { return this.children.length; }
  append(...items) { this.children.push(...items); }
  replaceChildren(...items) { this._text = ""; this.children = items; }
  addEventListener(type, callback) { this.events.set(type, callback); }
  setAttribute(name, value) { this[name] = value; }
  showModal() { this.open = true; }
  close() { this.open = false; }
  focus() {}
  select() {}
  remove() { this.removed = true; }
  click() { return this.events.get("click")?.({ preventDefault() {} }); }
}

function jsonResponse(value, status = 200) {
  return new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });
}

async function createApp(options = {}) {
  const elements = new Map();
  const document = {
    getElementById(id) { if (!elements.has(id)) elements.set(id, new Element()); return elements.get(id); },
    querySelectorAll() { return []; },
    createElement(tag) { return new Element(tag); },
    createTextNode(text) { const node = new Element("text"); node.textContent = text; return node; }
  };
  const storage = new Map();
  const location = { hash: "#key=sk-muse-test-local-key-00000000000000000000", pathname: "/", search: "", origin: "http://127.0.0.1:8317" };
  const requests = [];
  const accounts = options.accounts || [{ id: "account-1", email: "own@example.test", status: "ready", enabled: true }];
  const context = {
    document, location, URL, URLSearchParams, Headers, TextDecoder, AbortController, FileReader: class {},
    history: { replaceState() { location.hash = ""; } },
    window: { addEventListener() {}, confirm() { return true; } },
    sessionStorage: { getItem(key) { return storage.get(key) || null; }, setItem(key, value) { storage.set(key, value); }, removeItem(key) { storage.delete(key); } },
    navigator: { clipboard: { async writeText() {} } },
    requestAnimationFrame(callback) { callback(); },
    setTimeout() { return 1; }, clearTimeout() {},
    async fetch(url, init) {
      requests.push({ url, init });
      if (options.fetch) {
        const custom = options.fetch(url, init);
        if (custom) return custom;
      }
      if (url === "/api/status") return jsonResponse({ connected: true, busy: false, accounts });
      if (url === "/api/config") return jsonResponse({ base_url: location.origin + "/v1", models: ["muse", "muse-image"] });
      throw new Error("Unexpected request " + url);
    }
  };
  vm.runInNewContext(source, context, { filename: "app.js" });
  await new Promise(setImmediate);
  return { elements, requests, storage, location, element: (id) => document.getElementById(id) };
}

test("account badges match pool states and loaded does not imply upstream connectivity", async () => {
  const app = await createApp({ accounts: [
    { id: "1", email: "a@example.test", status: "ready", enabled: true },
    { id: "2", email: "b@example.test", status: "needs_login", enabled: true },
    { id: "3", email: "c@example.test", status: "quota_exhausted", enabled: true },
    { id: "4", email: "d@example.test", status: "rate_limited", enabled: true },
    { id: "5", email: "e@example.test", status: "ready", enabled: false }
  ] });
  assert.equal(app.element("connection-label").textContent, "5 个账号已载入");
  assert.equal(app.element("ready-accounts").textContent, "1");
  const text = app.element("account-list").textContent;
  for (const label of ["可用", "需要重新登录", "额度不足", "冷却中", "已停用"]) assert.ok(text.includes(label), label);
  assert.equal(app.location.hash, "");
  for (const request of app.requests) assert.match(request.init.headers.get("Authorization"), /^Bearer sk-muse-/);
});

test("local API key rejection opens the local key dialog", async () => {
  const app = await createApp({ fetch(url) {
    if (url === "/api/status") return jsonResponse({ error: { type: "local_access_error", message: "Invalid local key" } }, 401);
  } });
  assert.equal(app.element("key-dialog").open, true);
  assert.equal(app.element("key-error").textContent, "Invalid local key");
});

test("account quota shows weekly remaining reset time and official extra token balance", async () => {
  const app = await createApp({ accounts: [{ id: "quota-account", email: "own@example.test", status: "ready", enabled: true, usage: {
    plan: "Muse Free", updated_at: "2026-12-28T10:00:00Z",
    weekly: { used_percent: 5, remaining_percent: 95, resets_at: "2027-01-01T08:00:46Z", absolute_tokens_available: false },
    extra: { remaining_tokens: 4000000000, tokens_are_rounded: true, used_percent: 0, official_label: "0% used (4B tokens left)" }
  } }], fetch(url) { if (url === "/api/accounts/usage/refresh") return jsonResponse({ ok: true, queued: true }, 202); } });
  const text = app.element("account-list").textContent;
  for (const value of ["95%", "2027/01/01 16:00:46", "约 40亿 tokens", "官网未提供 token 总量", "邀请奖励等合并余额"]) assert.ok(text.includes(value), value);
  await app.element("refresh-all-usage").click();
  assert.equal(app.requests.filter((request) => request.url === "/api/accounts/usage/refresh").length, 1);
});

test("upstream account authentication errors keep the local API key dialog closed", async () => {
  const app = await createApp({ fetch(url) {
    if (url === "/v1/chat/completions") return jsonResponse({ error: { type: "upstream_authentication_error", code: "muse_authentication_required", message: "请在账号池中重新登录。" } }, 401);
  } });
  app.element("prompt").value = "你好";
  await app.element("send-button").click();
  assert.equal(app.element("key-dialog").open, false);
  assert.ok(app.element("messages").textContent.includes("请在账号池中重新登录。"));
});

test("SSE errors are shown without retrying or requesting a new local key", async () => {
  let submissions = 0;
  const app = await createApp({ fetch(url) {
    if (url === "/v1/chat/completions") {
      submissions++;
      return new Response('data: {"choices":[{"delta":{"content":"已输出部分"}}]}\n\ndata: {"error":{"message":"上游连接中断"}}\n\n', { headers: { "Content-Type": "text/event-stream" } });
    }
  } });
  app.element("prompt").value = "你好";
  await app.element("send-button").click();
  assert.equal(submissions, 1);
  assert.equal(app.element("key-dialog").open, false);
  assert.ok(app.element("messages").textContent.includes("已输出部分"));
  assert.ok(app.element("messages").textContent.includes("上游连接中断"));
});

test("canceling a pending login clears local form secrets and keeps the account pool", async () => {
  let canceled = false;
  const accounts = [{ id: "existing-account", email: "own@example.test", status: "ready", enabled: true }];
  const app = await createApp({ fetch(url, init) {
    if (url === "/api/status") return jsonResponse({
      connected: true, busy: !canceled, accounts,
      login: { id: "pending-login", stage: canceled ? "canceled" : "waiting_otp", done: canceled }
    });
    if (url === "/api/login/cancel") {
      assert.deepEqual(JSON.parse(init.body), { job_id: "pending-login" });
      canceled = true;
      return jsonResponse({ ok: true });
    }
  } });
  assert.equal(app.element("login-cancel").classes.has("hidden"), false);
  assert.ok(app.element("login-progress").textContent.includes("取消本次登录"));
  app.element("login-password").value = "one-time-password";
  app.element("login-cookie").value = "hatch_sess=private";
  app.element("otp-code").value = "123456";
  await app.element("login-cancel").click();
  assert.equal(canceled, true);
  assert.equal(app.element("login-password").value, "");
  assert.equal(app.element("login-cookie").value, "");
  assert.equal(app.element("otp-code").value, "");
  assert.ok(app.element("account-list").textContent.includes("own@example.test"));
  assert.equal(app.element("login-cancel").classes.has("hidden"), true);
  assert.equal(app.requests.some((request) => request.url.includes("logout") || request.url.includes("/accounts/remove")), false);
});

test("chat image and video modes have independent content and generation routes", async () => {
  let imageReady = false;
  let videoReady = false;
  const app = await createApp({ fetch(url, init) {
    if (url === "/v1/chat/completions") return new Response('data: {"choices":[{"delta":{"content":"文字对话保留在这里"}}]}\n\ndata: [DONE]\n\n', { headers: { "Content-Type": "text/event-stream" } });
    if (url === "/api/library?kind=image") return jsonResponse({ data: imageReady ? [{ kind: "image", url: "/media/picture.png", filename: "picture.png", created_at: "2026-12-28T10:00:00Z" }] : [] });
    if (url === "/api/library?kind=video") return jsonResponse({ data: videoReady ? [{ kind: "video", url: "/media/movie.mp4", filename: "movie.mp4", created_at: "2026-12-28T10:00:00Z" }] : [] });
    if (url === "/v1/images/generations") { imageReady = true; assert.equal(JSON.parse(init.body).response_format, "url"); return jsonResponse({ data: [{ url: "/media/picture.png" }] }); }
    if (url === "/api/videos/generations") { videoReady = true; assert.equal(JSON.parse(init.body).prompt, "无声山间云雾视频"); return jsonResponse({ data: [{ url: "/media/movie.mp4" }] }); }
    if (url === "/media/picture.png") return new Response(new Uint8Array([137, 80, 78, 71]), { headers: { "Content-Type": "image/png" } });
    if (url === "/media/movie.mp4") return new Response(new Uint8Array([0, 0, 0, 24]), { headers: { "Content-Type": "video/mp4" } });
  } });
  app.element("prompt").value = "在吗";
  await app.element("send-button").click();
  const chatHistory = app.storage.get("muse-local-chat");
  app.element("prompt").value = "尚未发送的对话草稿";
  await app.element("mode-image").click();
  await new Promise(setImmediate);
  assert.equal(app.element("chat-scroll").classes.has("hidden"), true);
  assert.equal(app.element("gallery-scroll").classes.has("hidden"), false);
  app.element("prompt").value = "山间云雾图片";
  await app.element("send-button").click();
  await new Promise(setImmediate);
  assert.equal(app.storage.get("muse-local-chat"), chatHistory);
  assert.equal(app.element("gallery-grid").children[0].children[0].children[0].tagName, "img");
  assert.equal(app.element("gallery-grid").textContent.includes("文字对话"), false);
  await app.element("mode-video").click();
  await new Promise(setImmediate);
  assert.equal(app.element("gallery-grid").children.length, 0);
  app.element("prompt").value = "无声山间云雾视频";
  await app.element("send-button").click();
  await new Promise(setImmediate);
  assert.equal(app.element("gallery-grid").children[0].children[0].children[0].tagName, "video");
  assert.equal(app.storage.get("muse-local-chat"), chatHistory);
  await app.element("mode-chat").click();
  assert.equal(app.element("prompt").value, "尚未发送的对话草稿");
  assert.equal(app.element("chat-scroll").classes.has("hidden"), false);
  assert.ok(app.element("messages").textContent.includes("文字对话保留在这里"));
  assert.equal(app.requests.filter((request) => request.url === "/v1/chat/completions").length, 1);
});
