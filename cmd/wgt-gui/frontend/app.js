// 前端只负责展示：所有操作通过 Wails 绑定转发给 Go 端的 VPNService，再由守护进程执行；
// 设置（登录自启、语言）由 SettingsService 保存在当前用户自己的配置目录。
import { Call } from "/wails/runtime.js";
import { setLanguage, t } from "./i18n.js";

const SERVICE = "main.VPNService";
const SETTINGS_SERVICE = "main.SettingsService";
const POLL_INTERVAL_MS = 2000;
const TOAST_DURATION_MS = 3000;

// 状态胶囊能显示的状态，文案 key 为 state.<状态>。
const KNOWN_STATES = ["loading", "unavailable", "disconnected", "connecting", "connected", "error"];

const elements = {
  pill: document.getElementById("state-pill"),
  viewLoading: document.getElementById("view-loading"),
  viewUnavailable: document.getElementById("view-unavailable"),
  viewEmpty: document.getElementById("view-empty"),
  viewTunnel: document.getElementById("view-tunnel"),
  unavailableDetail: document.getElementById("unavailable-detail"),
  retryButton: document.getElementById("retry-button"),
  serverSelect: document.getElementById("server-select"),
  removeButton: document.getElementById("remove-button"),
  server: document.getElementById("detail-server"),
  serverRow: document.getElementById("detail-server-row"),
  address: document.getElementById("detail-address"),
  traffic: document.getElementById("detail-traffic"),
  handshake: document.getElementById("detail-handshake"),
  message: document.getElementById("tunnel-message"),
  toggleButton: document.getElementById("toggle-button"),
  reimportButton: document.getElementById("reimport-button"),
  exportButton: document.getElementById("export-button"),
  versionText: document.getElementById("version-text"),
  configInput: document.getElementById("config-input"),
  importDialog: document.getElementById("import-dialog"),
  importName: document.getElementById("import-name"),
  importHint: document.getElementById("import-hint"),
  importConfirm: document.getElementById("import-confirm"),
  removeDialog: document.getElementById("remove-dialog"),
  removeText: document.getElementById("remove-text"),
  toast: document.getElementById("toast"),
  settingsButton: document.getElementById("settings-button"),
  settingsDialog: document.getElementById("settings-dialog"),
  settingLaunch: document.getElementById("setting-launch"),
  settingConnect: document.getElementById("setting-connect"),
  settingConnectHint: document.getElementById("setting-connect-hint"),
  settingLanguage: document.getElementById("setting-language"),
};

// 当前状态和是否有操作在进行中；操作进行时轮询结果不覆盖按钮状态。
let lastStatus = null;
let pendingAction = null;

// 下拉框里选中的服务器；轮询不改它，只在它被删掉或还没选过时跟随守护进程的默认服务器。
let selectedServer = null;

// 界面自身的版本，启动时读取一次；服务版本随每次状态查询更新。
let guiVersion = null;

// 运行平台（darwin / windows），决定标题栏布局和版本显示位置。
let platform = null;

// 设置对话框打开时读取到的设置，保存时在它的基础上修改。
let currentSettings = null;

function callService(method, ...args) {
  return Call.ByName(`${SERVICE}.${method}`, ...args);
}

function callSettings(method, ...args) {
  return Call.ByName(`${SETTINGS_SERVICE}.${method}`, ...args);
}

function errorText(error) {
  if (error && typeof error === "object" && "message" in error) {
    return String(error.message);
  }
  return String(error);
}

// 常见错误的结论（守护进程的原始错误是英文），原始信息附在后面便于排查。
const FRIENDLY_ERRORS = [
  ["pin mismatch", "error.pinMismatch"],
  ["status 404", "error.authFailed"],
  ["no such host", "error.noHost"],
  ["connection refused", "error.refused"],
  ["i/o timeout", "error.timeout"],
  ["no server imported", "error.noServer"],
  ["several servers imported", "error.selectServer"],
  ["server not found", "error.serverNotFound"],
  ["invalid server name", "error.invalidName"],
];

function friendlyError(message) {
  for (const [pattern, key] of FRIENDLY_ERRORS) {
    if (message.includes(pattern)) {
      return t("error.withDetail", { summary: t(key), detail: message });
    }
  }
  return message;
}

function isDaemonUnavailable(message) {
  return message.includes("not running") || message.includes("access denied");
}

function showView(view) {
  for (const candidate of [elements.viewLoading, elements.viewUnavailable, elements.viewEmpty, elements.viewTunnel]) {
    candidate.hidden = candidate !== view;
  }
}

function setPill(state) {
  elements.pill.dataset.state = state;
  elements.pill.textContent = KNOWN_STATES.includes(state) ? t(`state.${state}`) : state;
}

function formatBytes(bytes) {
  const units = ["B", "KB", "MB", "GB", "TB"];
  let value = bytes;
  let unitIndex = 0;
  while (value >= 1024 && unitIndex < units.length - 1) {
    value /= 1024;
    unitIndex += 1;
  }
  return `${value.toFixed(unitIndex === 0 ? 0 : 1)} ${units[unitIndex]}`;
}

function formatHandshake(timestamp) {
  const time = Date.parse(timestamp);
  if (!timestamp || Number.isNaN(time) || time <= 0) {
    return "—";
  }

  const seconds = Math.max(0, Math.round((Date.now() - time) / 1000));
  if (seconds < 60) {
    return t("handshake.seconds", { count: seconds });
  }
  return t("handshake.minutes", { count: Math.round(seconds / 60) });
}

function showMessage(text, tone) {
  elements.message.hidden = !text;
  elements.message.textContent = text ?? "";
  elements.message.dataset.tone = tone ?? "error";
}

function showToast(text) {
  elements.toast.textContent = text;
  elements.toast.hidden = false;
  clearTimeout(showToast.timer);
  showToast.timer = setTimeout(() => {
    elements.toast.hidden = true;
  }, TOAST_DURATION_MS);
}

// renderVersion 显示界面和服务的版本；两者都已知且不同时提示重新安装（多半是升级没装完整）。
// macOS 的版本信息在菜单栏的“关于”面板里，主窗口不显示。
function renderVersion(daemonVersion) {
  elements.versionText.hidden = platform === "darwin";
  if (!guiVersion) {
    return;
  }

  const isMismatch = Boolean(daemonVersion) && daemonVersion !== guiVersion;
  let text = t("version.text", { gui: guiVersion, daemon: daemonVersion || "—" });
  if (isMismatch) {
    text += t("version.mismatch");
  }

  elements.versionText.textContent = text;
  elements.versionText.dataset.tone = isMismatch ? "warning" : "";
}

function renderUnavailable(message) {
  // 服务不可用时旧状态已不可信，清掉，避免切换语言等重画时又显示出来。
  lastStatus = null;
  renderVersion(null);
  setPill("unavailable");
  showView(elements.viewUnavailable);
  elements.unavailableDetail.textContent = message;
  elements.reimportButton.hidden = true;
}

function isActiveState(state) {
  return state === "connected" || state === "connecting";
}

function hostOf(url) {
  try {
    return new URL(url).host;
  } catch {
    return "—";
  }
}

// renderServers 同步下拉框选项；列表没变时不重建，避免打断用户正在进行的选择。
function renderServers(status) {
  const servers = status.servers ?? [];
  const names = servers.map((server) => server.name);
  if (!names.includes(selectedServer)) {
    selectedServer = status.server || names[0] || null;
  }

  // 签名带上语言：切换语言后“配置无效”的标注要重新生成。
  const signature = JSON.stringify([document.documentElement.lang, servers]);
  if (elements.serverSelect.dataset.signature !== signature) {
    elements.serverSelect.replaceChildren(
      ...servers.map((server) => {
        const option = document.createElement("option");
        option.value = server.name;
        option.textContent = server.error ? t("server.invalid", { name: server.name }) : server.name;
        return option;
      }),
    );
    elements.serverSelect.dataset.signature = signature;
  }

  elements.serverSelect.value = selectedServer ?? "";
}

function renderStatus(status) {
  lastStatus = status;
  renderVersion(status.version);

  if (!status.has_config) {
    selectedServer = null;
    setPill("disconnected");
    showView(elements.viewEmpty);
    elements.reimportButton.hidden = true;
    return;
  }

  showView(elements.viewTunnel);
  elements.reimportButton.hidden = false;
  renderServers(status);

  // 地址、流量、握手只属于守护进程当前（或默认）的那台；选了别的服务器时只显示它的域名。
  const isActive = isActiveState(status.state);
  const isSelectedCurrent = selectedServer === status.server;
  const selected = status.servers?.find((server) => server.name === selectedServer);
  const host = selected?.server_url ? hostOf(selected.server_url) : "—";
  elements.server.textContent = host;
  elements.serverRow.hidden = host === selectedServer;
  elements.address.textContent = (isSelectedCurrent && status.addresses?.join(", ")) || "—";
  elements.traffic.textContent =
    isSelectedCurrent && isActive ? `${formatBytes(status.rx_bytes)} / ${formatBytes(status.tx_bytes)}` : "—";
  elements.handshake.textContent = isSelectedCurrent ? formatHandshake(status.last_handshake) : "—";

  if (pendingAction) {
    return;
  }

  setPill(status.state);
  elements.serverSelect.disabled = false;
  elements.removeButton.disabled = !selectedServer;

  // 连接中时的错误是“正在重试”的提示，用警告色；失败状态用错误色。
  if (status.state === "connecting") {
    showMessage(status.error ? t("message.retrying", { error: friendlyError(status.error) }) : "", "warning");
  } else if (status.state === "error") {
    showMessage(friendlyError(status.error), "error");
  } else {
    showMessage("");
  }

  elements.toggleButton.disabled = !selectedServer || Boolean(selected?.error);
  if (isActive && isSelectedCurrent) {
    elements.toggleButton.textContent = t("action.disconnect");
    elements.toggleButton.dataset.variant = "disconnect";
  } else {
    elements.toggleButton.textContent = connectLabel(status.state, isActive);
    elements.toggleButton.dataset.variant = "connect";
  }
}

// connectLabel 是“连接”按钮的文字：连着别的服务器时是切换，失败后是重试。
function connectLabel(state, isActive) {
  if (isActive) {
    return t("action.switchTo", { name: selectedServer });
  }
  if (state === "error") {
    return t("action.retryConnect");
  }
  return t("action.connect");
}

async function refresh() {
  try {
    renderStatus(await callService("Status"));
  } catch (error) {
    const message = errorText(error);
    if (isDaemonUnavailable(message)) {
      renderUnavailable(message);
    } else {
      setPill("error");
      showMessage(message, "error");
    }
  }
}

// runAction 执行一个操作：期间禁用按钮并显示进行中的文字，结束后立即刷新状态。
async function runAction(label, action) {
  pendingAction = label;
  elements.toggleButton.disabled = true;
  elements.serverSelect.disabled = true;
  elements.removeButton.disabled = true;
  elements.toggleButton.textContent = label;
  setPill("connecting");
  showMessage("");

  try {
    renderStatus(await action());
  } catch (error) {
    const message = errorText(error);
    if (isDaemonUnavailable(message)) {
      pendingAction = null;
      renderUnavailable(message);
      return;
    }
    pendingAction = null;
    await refresh();
    showMessage(friendlyError(message), "error");
    return;
  }

  pendingAction = null;
  await refresh();
}

// onToggle 断开正在使用的服务器，或者连接（切换到）下拉框选中的服务器。
function onToggle() {
  const isActive = lastStatus && isActiveState(lastStatus.state);
  if (isActive && selectedServer === lastStatus.server) {
    runAction(t("action.disconnecting"), () => callService("Disconnect"));
  } else {
    const name = selectedServer;
    runAction(t("action.connecting"), () => callService("Connect", name));
  }
}

function onServerSelected() {
  selectedServer = elements.serverSelect.value;
  if (lastStatus) {
    renderStatus(lastStatus);
  }
}

// openDialog 打开模态框，关闭时返回用户点的按钮值。
function openDialog(dialog) {
  return new Promise((resolve) => {
    dialog.returnValue = "";
    dialog.addEventListener("close", () => resolve(dialog.returnValue), { once: true });
    dialog.showModal();
  });
}

function onImportClicked() {
  elements.configInput.value = "";
  elements.configInput.click();
}

// defaultImportName 用配置里的域名作为默认名称，和命令行导入的规则一致；文件无法解析时留空让用户填。
function defaultImportName(content) {
  try {
    return new URL(JSON.parse(content).transport.url).hostname;
  } catch {
    return "";
  }
}

// updateImportHint 名称与已有服务器重名时提示会覆盖，并把按钮改成危险色。
function updateImportHint() {
  const name = elements.importName.value.trim();
  const exists = lastStatus?.servers?.some((server) => server.name === name) ?? false;
  const inUse = exists && name === lastStatus?.server && isActiveState(lastStatus?.state);

  let hint = t("import.hint");
  if (inUse) {
    hint = t("import.inUse", { name });
  } else if (exists) {
    hint = t("import.exists", { name });
  }

  elements.importHint.textContent = hint;
  elements.importHint.dataset.tone = exists ? "warning" : "";
  elements.importConfirm.textContent = exists ? t("action.overwrite") : t("action.add");
  elements.importConfirm.classList.toggle("button-danger", exists);
  elements.importConfirm.classList.toggle("button-primary", !exists);
}

async function onConfigSelected() {
  const file = elements.configInput.files?.[0];
  if (!file) {
    return;
  }

  const content = await file.text();
  elements.importName.value = defaultImportName(content);
  updateImportHint();

  if ((await openDialog(elements.importDialog)) !== "confirm") {
    return;
  }

  const name = elements.importName.value.trim();
  try {
    renderStatus(await callService("ImportConfig", content, name));
    selectedServer = name;
    renderStatus(lastStatus);
    showToast(t("import.done", { name }));
  } catch (error) {
    showToast(t("import.failed", { error: friendlyError(errorText(error)) }));
  }
}

async function onRemoveClicked() {
  const name = selectedServer;
  if (!name) {
    return;
  }

  let text = t("remove.text", { name });
  if (name === lastStatus?.server && isActiveState(lastStatus?.state)) {
    text += t("remove.textActive");
  }
  elements.removeText.textContent = text;

  if ((await openDialog(elements.removeDialog)) !== "confirm") {
    return;
  }

  try {
    selectedServer = null;
    renderStatus(await callService("RemoveServer", name));
    showToast(t("remove.done", { name }));
  } catch (error) {
    showToast(t("remove.failed", { error: friendlyError(errorText(error)) }));
    await refresh();
  }
}

async function loadAppInfo() {
  try {
    const info = await callService("AppInfo");
    guiVersion = info.version;
    platform = info.platform;
    document.documentElement.dataset.platform = platform;
    elements.exportButton.hidden = !info.supports_diagnostics;
    renderVersion(lastStatus?.version);
  } catch (error) {
    elements.versionText.textContent = t("version.loadFailed", { error: errorText(error) });
  }
}

// onExport 弹出保存对话框导出诊断包；用户取消时后端返回空路径，不提示。
async function onExport() {
  elements.exportButton.disabled = true;
  elements.exportButton.textContent = t("action.exporting");

  try {
    const path = await callService("ExportDiagnostics");
    if (path) {
      showToast(t("export.done", { file: path.split("/").pop() }));
    }
  } catch (error) {
    showToast(t("export.failed", { error: errorText(error) }));
  } finally {
    elements.exportButton.disabled = false;
    elements.exportButton.textContent = t("action.export");
  }
}

// applyLanguage 切换静态文案，再按最新状态重画动态文案（按钮、胶囊、版本等）。
function applyLanguage(language) {
  setLanguage(language);
  renderVersion(lastStatus?.version);
  if (lastStatus) {
    renderStatus(lastStatus);
  } else {
    setPill(elements.pill.dataset.state);
  }
}

// loadSettings 启动时读取设置并应用界面语言；读不到时保持中文，不影响连接功能。
async function loadSettings() {
  try {
    currentSettings = await callSettings("Get");
    applyLanguage(currentSettings.resolved_language);
  } catch (error) {
    applyLanguage("zh");
    showToast(t("settings.loadFailed", { error: errorText(error) }));
  }
}

// updateConnectSetting 登录后启动关闭时，登录后自动连接不可选。
function updateConnectSetting() {
  const canConnectOnLogin = elements.settingLaunch.checked;
  elements.settingConnect.disabled = !canConnectOnLogin;
  elements.settingConnectHint.textContent = canConnectOnLogin ? t("settings.connectHint") : t("settings.connectDisabled");
}

// onSettingsClicked 打开设置对话框，每次打开都重新读取（登录项可能在系统设置里被改过），保存后立即生效。
async function onSettingsClicked() {
  try {
    currentSettings = await callSettings("Get");
  } catch (error) {
    showToast(t("settings.loadFailed", { error: errorText(error) }));
    return;
  }

  elements.settingLaunch.checked = currentSettings.launch_at_login;
  elements.settingConnect.checked = currentSettings.connect_on_login;
  elements.settingLanguage.value = currentSettings.language;
  updateConnectSetting();

  if ((await openDialog(elements.settingsDialog)) !== "confirm") {
    return;
  }

  try {
    currentSettings = await callSettings("Save", {
      ...currentSettings,
      launch_at_login: elements.settingLaunch.checked,
      connect_on_login: elements.settingConnect.checked,
      language: elements.settingLanguage.value,
    });
    applyLanguage(currentSettings.resolved_language);
    showToast(t("settings.saved"));
  } catch (error) {
    showToast(t("settings.saveFailed", { error: errorText(error) }));
  }
}

elements.toggleButton.addEventListener("click", onToggle);
elements.settingsButton.addEventListener("click", onSettingsClicked);
elements.settingLaunch.addEventListener("change", updateConnectSetting);
elements.serverSelect.addEventListener("change", onServerSelected);
elements.removeButton.addEventListener("click", onRemoveClicked);
elements.importName.addEventListener("input", updateImportHint);
elements.exportButton.addEventListener("click", onExport);
elements.retryButton.addEventListener("click", () => {
  setPill("loading");
  showView(elements.viewLoading);
  refresh();
});
for (const button of document.querySelectorAll(".import-button")) {
  button.addEventListener("click", onImportClicked);
}
elements.configInput.addEventListener("change", onConfigSelected);

loadSettings();
loadAppInfo();
refresh();
setInterval(() => {
  if (!pendingAction) {
    refresh();
  }
}, POLL_INTERVAL_MS);
