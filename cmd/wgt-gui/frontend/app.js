// 前端只负责展示：所有操作通过 Wails 绑定转发给 Go 端的 VPNService，再由守护进程执行。
import { Call } from "/wails/runtime.js";

const SERVICE = "main.VPNService";
const POLL_INTERVAL_MS = 2000;
const TOAST_DURATION_MS = 3000;

const STATE_LABELS = {
  loading: "读取中",
  unavailable: "服务异常",
  disconnected: "未连接",
  connecting: "正在连接",
  connected: "已连接",
  error: "连接失败",
};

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
};

// 当前状态和是否有操作在进行中；操作进行时轮询结果不覆盖按钮状态。
let lastStatus = null;
let pendingAction = null;

// 下拉框里选中的服务器；轮询不改它，只在它被删掉或还没选过时跟随守护进程的默认服务器。
let selectedServer = null;

const IMPORT_HINT = "只能用字母、数字和 . _ -，例如 sg、jp。";

// 界面自身的版本，启动时读取一次；服务版本随每次状态查询更新。
let guiVersion = null;

function callService(method, ...args) {
  return Call.ByName(`${SERVICE}.${method}`, ...args);
}

function errorText(error) {
  if (error && typeof error === "object" && "message" in error) {
    return String(error.message);
  }
  return String(error);
}

// 常见错误的中文结论，原始信息附在后面便于排查。
const FRIENDLY_ERRORS = [
  ["pin mismatch", "服务器证书与配置不符，可能遭到劫持或配置已过期"],
  ["status 404", "认证失败，请联系管理员确认账号是否有效"],
  ["no such host", "无法解析服务器域名，请检查网络"],
  ["connection refused", "服务器拒绝连接"],
  ["i/o timeout", "连接服务器超时，请检查网络"],
  ["no server imported", "还没有导入服务器"],
  ["several servers imported", "请先在主窗口选择要连接的服务器"],
  ["server not found", "服务器不存在，可能已被删除"],
  ["invalid server name", "名称只能用字母、数字和 . _ -"],
];

function friendlyError(message) {
  for (const [pattern, summary] of FRIENDLY_ERRORS) {
    if (message.includes(pattern)) {
      return `${summary}（${message}）`;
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
  elements.pill.textContent = STATE_LABELS[state] ?? state;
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
    return `${seconds} 秒前`;
  }
  return `${Math.round(seconds / 60)} 分钟前`;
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
function renderVersion(daemonVersion) {
  if (!guiVersion) {
    return;
  }

  const isMismatch = Boolean(daemonVersion) && daemonVersion !== guiVersion;
  let text = `界面 ${guiVersion} · 服务 ${daemonVersion || "—"}`;
  if (isMismatch) {
    text += "（版本不一致，请重新安装）";
  }

  elements.versionText.textContent = text;
  elements.versionText.dataset.tone = isMismatch ? "warning" : "";
}

function renderUnavailable(message) {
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

  const signature = JSON.stringify(servers);
  if (elements.serverSelect.dataset.signature !== signature) {
    elements.serverSelect.replaceChildren(
      ...servers.map((server) => {
        const option = document.createElement("option");
        option.value = server.name;
        option.textContent = server.error ? `${server.name}（配置无效）` : server.name;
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
  elements.server.textContent = selected?.server_url ? hostOf(selected.server_url) : "—";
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
    showMessage(status.error ? `正在重试：${friendlyError(status.error)}` : "", "warning");
  } else if (status.state === "error") {
    showMessage(friendlyError(status.error), "error");
  } else {
    showMessage("");
  }

  elements.toggleButton.disabled = !selectedServer || Boolean(selected?.error);
  if (isActive && isSelectedCurrent) {
    elements.toggleButton.textContent = "断开";
    elements.toggleButton.dataset.variant = "disconnect";
  } else {
    elements.toggleButton.textContent = isActive ? `切换到 ${selectedServer}` : status.state === "error" ? "重试连接" : "连接";
    elements.toggleButton.dataset.variant = "connect";
  }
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
    runAction("正在断开…", () => callService("Disconnect"));
  } else {
    const name = selectedServer;
    runAction("正在连接…", () => callService("Connect", name));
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

  let hint = IMPORT_HINT;
  if (inUse) {
    hint = `已有同名服务器「${name}」且正在使用，覆盖后下次连接时生效。`;
  } else if (exists) {
    hint = `已有同名服务器「${name}」，添加后会覆盖它。`;
  }

  elements.importHint.textContent = hint;
  elements.importHint.dataset.tone = exists ? "warning" : "";
  elements.importConfirm.textContent = exists ? "覆盖" : "添加";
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
    showToast(`已添加服务器「${name}」，可以连接了`);
  } catch (error) {
    showToast(`导入失败：${friendlyError(errorText(error))}`);
  }
}

async function onRemoveClicked() {
  const name = selectedServer;
  if (!name) {
    return;
  }

  let text = `将删除「${name}」的配置，之后需要重新导入才能连接。`;
  if (name === lastStatus?.server && isActiveState(lastStatus?.state)) {
    text += "当前正在连接，会先断开。";
  }
  elements.removeText.textContent = text;

  if ((await openDialog(elements.removeDialog)) !== "confirm") {
    return;
  }

  try {
    selectedServer = null;
    renderStatus(await callService("RemoveServer", name));
    showToast(`已删除服务器「${name}」`);
  } catch (error) {
    showToast(`删除失败：${friendlyError(errorText(error))}`);
    await refresh();
  }
}

async function loadAppInfo() {
  try {
    const info = await callService("AppInfo");
    guiVersion = info.version;
    elements.exportButton.hidden = !info.supports_diagnostics;
    renderVersion(lastStatus?.version);
  } catch (error) {
    elements.versionText.textContent = `读取版本失败：${errorText(error)}`;
  }
}

// onExport 弹出保存对话框导出诊断包；用户取消时后端返回空路径，不提示。
async function onExport() {
  const label = elements.exportButton.textContent;
  elements.exportButton.disabled = true;
  elements.exportButton.textContent = "正在导出…";

  try {
    const path = await callService("ExportDiagnostics");
    if (path) {
      showToast(`诊断包已保存：${path.split("/").pop()}`);
    }
  } catch (error) {
    showToast(`导出失败：${errorText(error)}`);
  } finally {
    elements.exportButton.disabled = false;
    elements.exportButton.textContent = label;
  }
}

elements.toggleButton.addEventListener("click", onToggle);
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

loadAppInfo();
refresh();
setInterval(() => {
  if (!pendingAction) {
    refresh();
  }
}, POLL_INTERVAL_MS);
