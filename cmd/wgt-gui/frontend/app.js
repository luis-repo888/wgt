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
  confirmDialog: document.getElementById("confirm-dialog"),
  toast: document.getElementById("toast"),
};

// 当前状态和是否有操作在进行中；操作进行时轮询结果不覆盖按钮状态。
let lastStatus = null;
let pendingAction = null;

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
  ["no client config", "还没有导入配置"],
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

function renderStatus(status) {
  lastStatus = status;
  renderVersion(status.version);

  if (!status.has_config) {
    setPill("disconnected");
    showView(elements.viewEmpty);
    elements.reimportButton.hidden = true;
    return;
  }

  showView(elements.viewTunnel);
  elements.reimportButton.hidden = false;

  const isActive = status.state === "connected" || status.state === "connecting";
  elements.server.textContent = status.server_url ? new URL(status.server_url).host : "—";
  elements.address.textContent = status.addresses?.join(", ") || "—";
  elements.traffic.textContent = isActive ? `${formatBytes(status.rx_bytes)} / ${formatBytes(status.tx_bytes)}` : "—";
  elements.handshake.textContent = formatHandshake(status.last_handshake);

  if (pendingAction) {
    return;
  }

  setPill(status.state);

  // 连接中时的错误是“正在重试”的提示，用警告色；失败状态用错误色。
  if (status.state === "connecting") {
    showMessage(status.error ? `正在重试：${friendlyError(status.error)}` : "", "warning");
  } else if (status.state === "error") {
    showMessage(friendlyError(status.error), "error");
  } else {
    showMessage("");
  }

  elements.toggleButton.disabled = false;
  elements.toggleButton.textContent = isActive ? "断开" : status.state === "error" ? "重试连接" : "连接";
  elements.toggleButton.dataset.variant = isActive ? "disconnect" : "connect";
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

function onToggle() {
  const isActive = lastStatus && (lastStatus.state === "connected" || lastStatus.state === "connecting");
  if (isActive) {
    runAction("正在断开…", () => callService("Disconnect"));
  } else {
    runAction("正在连接…", () => callService("Connect"));
  }
}

function confirmReplace() {
  return new Promise((resolve) => {
    elements.confirmDialog.returnValue = "";
    elements.confirmDialog.addEventListener(
      "close",
      () => resolve(elements.confirmDialog.returnValue === "confirm"),
      { once: true },
    );
    elements.confirmDialog.showModal();
  });
}

async function onImportClicked() {
  if (lastStatus?.has_config && !(await confirmReplace())) {
    return;
  }
  elements.configInput.value = "";
  elements.configInput.click();
}

async function onConfigSelected() {
  const file = elements.configInput.files?.[0];
  if (!file) {
    return;
  }

  try {
    if (lastStatus && (lastStatus.state === "connected" || lastStatus.state === "connecting")) {
      await callService("Disconnect");
    }
    renderStatus(await callService("ImportConfig", await file.text()));
    showToast("配置已导入，可以连接了");
  } catch (error) {
    showToast(`导入失败：${friendlyError(errorText(error))}`);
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
