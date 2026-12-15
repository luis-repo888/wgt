; wgt VPN Windows 安装程序（NSIS）。
; 由 Makefile 调用：makensis -DVERSION=... -DBIN_DIR=... -DOUT_FILE=... installer.nsi
;
; 安装内容：wgt-client.exe（以系统服务运行）、wgt-gui.exe（托盘界面，登录后自启）、wintun.dll。
; 配置目录 C:\ProgramData\wgt 只允许 SYSTEM 和 Administrators 访问，里面有私钥。

Unicode true
!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "x64.nsh"

!define APP_NAME "wgt VPN"
!define SERVICE_NAME "wgt-client"
!define GUI_EXE "wgt-gui.exe"
!define CLIENT_EXE "wgt-client.exe"
!define UNINSTALL_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\wgt"
!define RUN_KEY "Software\Microsoft\Windows\CurrentVersion\Run"
; 界面登记登录自启时用的 Run 值名，与 cmd/wgt-gui/autostart.go 的 loginItemID 一致。
!define GUI_LOGIN_ITEM "com.wgt.gui"

; 服务停止后等待隧道清理完成的时间（毫秒）。
!define SERVICE_STOP_WAIT_MS 3000

Name "${APP_NAME} ${VERSION}"
OutFile "${OUT_FILE}"
InstallDir "$PROGRAMFILES64\wgt"
RequestExecutionLevel admin
SetCompressor /SOLID lzma

; 安装和卸载程序的图标；路径相对本脚本所在目录，由 packaging/icons/generate.sh 生成。
!define MUI_ICON "wgt.ico"
!define MUI_UNICON "wgt.ico"

!define MUI_FINISHPAGE_RUN "$INSTDIR\${GUI_EXE}"
!define MUI_FINISHPAGE_RUN_TEXT "启动 ${APP_NAME}"

!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "SimpChinese"

Function .onInit
  ${IfNot} ${RunningX64}
    MessageBox MB_ICONSTOP "${APP_NAME} 只支持 64 位 Windows。"
    Abort
  ${EndIf}
  SetRegView 64
FunctionEnd

; 停止并删除旧服务，关闭正在运行的界面，升级安装和卸载共用。
!macro StopEverything
  nsExec::Exec 'sc.exe stop ${SERVICE_NAME}'
  Sleep ${SERVICE_STOP_WAIT_MS}
  nsExec::Exec 'sc.exe delete ${SERVICE_NAME}'
  nsExec::Exec 'taskkill.exe /IM ${GUI_EXE} /F'
!macroend

Section "Install"
  SetShellVarContext all
  !insertmacro StopEverything

  SetOutPath "$INSTDIR"
  File "${BIN_DIR}\${CLIENT_EXE}"
  File "${BIN_DIR}\${GUI_EXE}"
  File "${BIN_DIR}\wintun.dll"

  ; SetShellVarContext all 之后 $APPDATA 指向 C:\ProgramData。
  ; 配置目录：去掉继承权限，只授权 SYSTEM（S-1-5-18）和 Administrators（S-1-5-32-544）。
  CreateDirectory "$APPDATA\wgt"
  nsExec::Exec 'icacls.exe "$APPDATA\wgt" /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F'

  ; 系统服务：开机自动启动，但不自动连接，由用户在界面里点“连接”。
  nsExec::ExecToLog 'sc.exe create ${SERVICE_NAME} binPath= "\"$INSTDIR\${CLIENT_EXE}\" run" start= auto DisplayName= "${APP_NAME} client"'
  nsExec::Exec 'sc.exe description ${SERVICE_NAME} "WireGuard over WebSocket VPN client"'
  nsExec::Exec 'sc.exe failure ${SERVICE_NAME} reset= 86400 actions= restart/5000/restart/5000/restart/5000'
  nsExec::ExecToLog 'sc.exe start ${SERVICE_NAME}'

  ; 登录自启改由界面按用户写 HKCU（设置里可关）；旧版写的是对所有用户生效的 HKLM，升级时删掉，否则会启动两次。
  DeleteRegValue HKLM "${RUN_KEY}" "${APP_NAME}"
  CreateShortcut "$SMPROGRAMS\${APP_NAME}.lnk" "$INSTDIR\${GUI_EXE}"

  WriteUninstaller "$INSTDIR\uninstall.exe"
  WriteRegStr HKLM "${UNINSTALL_KEY}" "DisplayName" "${APP_NAME}"
  WriteRegStr HKLM "${UNINSTALL_KEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKLM "${UNINSTALL_KEY}" "Publisher" "wgt"
  WriteRegStr HKLM "${UNINSTALL_KEY}" "DisplayIcon" "$INSTDIR\${GUI_EXE}"
  WriteRegStr HKLM "${UNINSTALL_KEY}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegDWORD HKLM "${UNINSTALL_KEY}" "NoModify" 1
  WriteRegDWORD HKLM "${UNINSTALL_KEY}" "NoRepair" 1
SectionEnd

Function un.onInit
  SetRegView 64
FunctionEnd

Section "Uninstall"
  SetShellVarContext all
  ; 服务停止时守护进程会断开隧道并还原路由和 DNS。
  !insertmacro StopEverything

  Delete "$INSTDIR\${CLIENT_EXE}"
  Delete "$INSTDIR\${GUI_EXE}"
  Delete "$INSTDIR\wintun.dll"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"

  Delete "$SMPROGRAMS\${APP_NAME}.lnk"
  DeleteRegValue HKLM "${RUN_KEY}" "${APP_NAME}"
  ; 只能删掉执行卸载的用户自己的登录自启；其他用户留下的项指向已删除的程序，登录时会被跳过。
  DeleteRegValue HKCU "${RUN_KEY}" "${GUI_LOGIN_ITEM}"
  DeleteRegKey HKLM "${UNINSTALL_KEY}"

  ; 删除配置会丢失私钥，默认保留，需要用户明确确认。
  MessageBox MB_YESNO|MB_ICONQUESTION|MB_DEFBUTTON2 "是否同时删除连接配置（包含私钥）？$\n选择“否”可在重新安装后继续使用。" IDNO keep_config
    RMDir /r "$APPDATA\wgt"
  keep_config:
SectionEnd
