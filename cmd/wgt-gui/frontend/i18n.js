// 主窗口的中英文案；托盘菜单的文字在 Go 端 i18n.go。
// 静态文字在 HTML 里用 data-i18n（以及 data-i18n-title / data-i18n-aria-label）标记，动态文字用 t()。

export const MESSAGES = {
  zh: {
    "state.loading": "读取中",
    "state.unavailable": "服务异常",
    "state.disconnected": "未连接",
    "state.connecting": "正在连接",
    "state.connected": "已连接",
    "state.error": "连接失败",

    "loading.text": "正在读取连接状态…",
    "unavailable.title": "后台服务未运行",
    "unavailable.text": "请确认 wgt-client 服务已安装并启动后重试。",
    "empty.title": "还没有服务器",
    "empty.text": "请导入管理员发给你的配置文件（.json）。",

    "server.label": "服务器",
    "server.remove": "删除",
    "server.removeLabel": "删除所选服务器",
    "server.editLabel": "编辑所选服务器",
    "server.invalid": "{name}（配置无效）",
    "detail.server": "地址",
    "detail.address": "本机地址",
    "detail.traffic": "接收 / 发送",
    "detail.handshake": "最近握手",
    "handshake.seconds": "{count} 秒前",
    "handshake.minutes": "{count} 分钟前",

    "action.retry": "重试",
    "action.importFile": "导入配置文件",
    "action.connect": "连接",
    "action.disconnect": "断开",
    "action.retryConnect": "重试连接",
    "action.switchTo": "切换到 {name}",
    "action.connecting": "正在连接…",
    "action.disconnecting": "正在断开…",
    "action.cancel": "取消",
    "action.add": "添加",
    "action.overwrite": "覆盖",
    "action.remove": "删除",
    "action.save": "保存",
    "action.addServer": "添加服务器",
    "action.export": "导出诊断包",
    "action.exporting": "正在导出…",
    "action.settings": "设置",

    "message.retrying": "正在重试：{error}",
    "version.text": "界面 {gui} · 服务 {daemon}",
    "version.mismatch": "（版本不一致，请重新安装）",
    "version.loadFailed": "读取版本失败：{error}",

    "config.inputLabel": "选择配置文件",
    "import.title": "添加服务器",
    "import.name": "名称",
    "import.hint": "只能用字母、数字和 . _ -，例如 sg、jp。",
    "import.exists": "已有同名服务器「{name}」，添加后会覆盖它。",
    "import.inUse": "已有同名服务器「{name}」且正在使用，覆盖后下次连接时生效。",
    "import.done": "已添加服务器「{name}」，可以连接了",
    "import.failed": "导入失败：{error}",

    "edit.title": "编辑服务器",
    "edit.routes": "路由",
    "edit.routesAll": "全部流量",
    "edit.routesCustom": "指定网段",
    "edit.routesHint": "每行一个网段，例如 10.66.0.0/24",
    "edit.reconnectHint": "这台服务器正在使用，保存后会重新连接。",
    "edit.invalidName": "只能用字母、数字和 . _ -",
    "edit.nameTaken": "已有同名服务器",
    "edit.invalidRoute": "无效的网段：{value}",
    "edit.noRoute": "至少填一个网段",
    "edit.saving": "正在保存…",
    "edit.done": "已保存服务器「{name}」",
    "edit.failed": "保存失败：{error}",

    "remove.title": "删除服务器？",
    "remove.text": "将删除「{name}」的配置，之后需要重新导入才能连接。",
    "remove.textActive": "当前正在连接，会先断开。",
    "remove.done": "已删除服务器「{name}」",
    "remove.failed": "删除失败：{error}",

    "export.done": "诊断包已保存：{file}",
    "export.failed": "导出失败：{error}",

    "settings.title": "设置",
    "settings.launch": "登录后启动 wgt",
    "settings.connect": "登录后自动连接",
    "settings.connectHint": "登录后连接上次使用的服务器。",
    "settings.connectDisabled": "需要先开启「登录后启动 wgt」。",
    "settings.language": "语言",
    "settings.languageSystem": "跟随系统",
    "settings.saved": "设置已保存",
    "settings.saveFailed": "保存设置失败：{error}",
    "settings.loadFailed": "读取设置失败：{error}",

    "error.withDetail": "{summary}（{detail}）",
    "error.pinMismatch": "服务器证书与配置不符，可能遭到劫持或配置已过期",
    "error.authFailed": "认证失败，请联系管理员确认账号是否有效",
    "error.noHost": "无法解析服务器域名，请检查网络",
    "error.refused": "服务器拒绝连接",
    "error.timeout": "连接服务器超时，请检查网络",
    "error.noServer": "还没有导入服务器",
    "error.selectServer": "请先在主窗口选择要连接的服务器",
    "error.serverNotFound": "服务器不存在，可能已被删除",
    "error.invalidName": "名称只能用字母、数字和 . _ -",
    "error.serverExists": "已有同名服务器",
  },
  en: {
    "state.loading": "Loading",
    "state.unavailable": "Service error",
    "state.disconnected": "Disconnected",
    "state.connecting": "Connecting",
    "state.connected": "Connected",
    "state.error": "Failed",

    "loading.text": "Reading connection status…",
    "unavailable.title": "Background service is not running",
    "unavailable.text": "Make sure the wgt-client service is installed and running, then try again.",
    "empty.title": "No servers yet",
    "empty.text": "Import the configuration file (.json) your administrator sent you.",

    "server.label": "Server",
    "server.remove": "Remove",
    "server.removeLabel": "Remove the selected server",
    "server.editLabel": "Edit the selected server",
    "server.invalid": "{name} (invalid config)",
    "detail.server": "Host",
    "detail.address": "Local address",
    "detail.traffic": "Received / Sent",
    "detail.handshake": "Last handshake",
    "handshake.seconds": "{count}s ago",
    "handshake.minutes": "{count} min ago",

    "action.retry": "Retry",
    "action.importFile": "Import config file",
    "action.connect": "Connect",
    "action.disconnect": "Disconnect",
    "action.retryConnect": "Retry",
    "action.switchTo": "Switch to {name}",
    "action.connecting": "Connecting…",
    "action.disconnecting": "Disconnecting…",
    "action.cancel": "Cancel",
    "action.add": "Add",
    "action.overwrite": "Overwrite",
    "action.remove": "Remove",
    "action.save": "Save",
    "action.addServer": "Add server",
    "action.export": "Export diagnostics",
    "action.exporting": "Exporting…",
    "action.settings": "Settings",

    "message.retrying": "Retrying: {error}",
    "version.text": "App {gui} · Service {daemon}",
    "version.mismatch": " (versions differ, please reinstall)",
    "version.loadFailed": "Failed to read version: {error}",

    "config.inputLabel": "Choose a config file",
    "import.title": "Add server",
    "import.name": "Name",
    "import.hint": "Letters, digits and . _ - only, e.g. sg or jp.",
    "import.exists": "A server named \"{name}\" already exists and will be overwritten.",
    "import.inUse": "A server named \"{name}\" exists and is in use; the new config applies on the next connection.",
    "import.done": "Added server \"{name}\", ready to connect",
    "import.failed": "Import failed: {error}",

    "edit.title": "Edit server",
    "edit.routes": "Routes",
    "edit.routesAll": "All traffic",
    "edit.routesCustom": "Specific networks",
    "edit.routesHint": "One network per line, e.g. 10.66.0.0/24",
    "edit.reconnectHint": "This server is in use and will reconnect after saving.",
    "edit.invalidName": "Letters, digits and . _ - only",
    "edit.nameTaken": "A server with this name already exists",
    "edit.invalidRoute": "Invalid network: {value}",
    "edit.noRoute": "Enter at least one network",
    "edit.saving": "Saving…",
    "edit.done": "Saved server \"{name}\"",
    "edit.failed": "Save failed: {error}",

    "remove.title": "Remove server?",
    "remove.text": "The config for \"{name}\" will be removed. You will need to import it again to connect.",
    "remove.textActive": " It is connected now and will be disconnected first.",
    "remove.done": "Removed server \"{name}\"",
    "remove.failed": "Remove failed: {error}",

    "export.done": "Diagnostics saved: {file}",
    "export.failed": "Export failed: {error}",

    "settings.title": "Settings",
    "settings.launch": "Launch wgt at login",
    "settings.connect": "Connect at login",
    "settings.connectHint": "Connects to the last used server after you log in.",
    "settings.connectDisabled": "Turn on \"Launch wgt at login\" first.",
    "settings.language": "Language",
    "settings.languageSystem": "System default",
    "settings.saved": "Settings saved",
    "settings.saveFailed": "Failed to save settings: {error}",
    "settings.loadFailed": "Failed to read settings: {error}",

    "error.withDetail": "{summary} ({detail})",
    "error.pinMismatch": "The server certificate does not match the config; the connection may be intercepted or the config is outdated",
    "error.authFailed": "Authentication failed, ask your administrator whether the account is still valid",
    "error.noHost": "Cannot resolve the server name, check your network",
    "error.refused": "The server refused the connection",
    "error.timeout": "Timed out connecting to the server, check your network",
    "error.noServer": "No server imported yet",
    "error.selectServer": "Select the server to connect to in the main window first",
    "error.serverNotFound": "The server does not exist; it may have been removed",
    "error.invalidName": "Names may only contain letters, digits and . _ -",
    "error.serverExists": "A server with this name already exists",
  },
};

const FALLBACK_LANGUAGE = "zh";

// HTML_LANG 是 <html lang> 的取值，影响屏幕阅读器的发音和字体选择。
const HTML_LANG = { zh: "zh-CN", en: "en" };

let currentLanguage = FALLBACK_LANGUAGE;

// t 取当前语言的文案，{name} 形式的占位符用 params 替换；找不到时退回中文，再找不到返回 key。
export function t(key, params = {}) {
  const template = MESSAGES[currentLanguage][key] ?? MESSAGES[FALLBACK_LANGUAGE][key] ?? key;
  return template.replace(/\{(\w+)\}/g, (placeholder, name) => (name in params ? String(params[name]) : placeholder));
}

// setLanguage 切换语言并刷新页面上所有带 data-i18n 标记的元素；未知语言按中文处理。
export function setLanguage(language) {
  currentLanguage = language in MESSAGES ? language : FALLBACK_LANGUAGE;
  document.documentElement.lang = HTML_LANG[currentLanguage];

  for (const element of document.querySelectorAll("[data-i18n]")) {
    element.textContent = t(element.dataset.i18n);
  }
  for (const element of document.querySelectorAll("[data-i18n-title]")) {
    element.title = t(element.dataset.i18nTitle);
  }
  for (const element of document.querySelectorAll("[data-i18n-aria-label]")) {
    element.setAttribute("aria-label", t(element.dataset.i18nAriaLabel));
  }
}
