ego-relay Windows connector
===========================

这包把远程 Windows 主机上的 ego(lite) 接到家里的 ego-relay。
connector 以普通用户会话运行，只主动出站到 relay 的 8009 端口，不监听入站端口。

安装
----
1. 解压到一个本地目录（不要直接在压缩包里运行）。
2. 确认 ego(lite) 已安装、已完成首次设置并正在运行。
   公开构建不含 connector.json：先把 connector.example.json 复制为
   connector.json，填入管理界面签发的 relay_url 和 browser token。
3. 在普通 PowerShell 窗口（不要“以管理员身份运行”）执行：

     powershell -ExecutionPolicy Bypass -File .\install.ps1

   若刚由 example 生成配置，脚本会注册任务但暂不启动；填好配置后运行：

     Start-ScheduledTask -TaskName ego-relay-connector

4. 登录管理界面（https://<relay-host>:8009/），确认 browser-win 显示在线。

升级已有安装
------------
重新解压新包，仍用普通 PowerShell 执行 install.ps1。安装脚本会先停止旧任务、
替换 exe，并保留已有的 %LOCALAPPDATA%\ego-relay\connector.json（token 和
ego_browser 路径不会丢），最后重新启动任务。升级后 connector 应显示
capabilities 包含 file/live。

如果 connector.log 报找不到 ego-browser：
  - 先在 PowerShell 里运行：Get-Command ego-browser.exe
  - 如果找到了，但计划任务的环境里找不到，编辑：
      %LOCALAPPDATA%\ego-relay\connector.json
    把 ego_browser 改成 Get-Command 输出的完整路径，保存后重启任务：
      Stop-ScheduledTask ego-relay-connector; Start-ScheduledTask ego-relay-connector
  - 常见安装路径在 %LOCALAPPDATA%\Programs\Citro Labs\ego lite\Application 下。

注意
----
- 不要用管理员权限或 SYSTEM 运行；ego-browser 在提权会话里可能以 exit code 9 退出。
- 计划任务在用户登录时启动；ego(lite) 必须保持运行，且建议保持正常的交互登录会话。
- connector 收到的脚本会以当前 Windows 用户权限在 Node 里执行，等价于远程代码执行权限。
  请保管好 connector.json 中的 token。
- 文件桥只能访问 file_root（默认 %LOCALAPPDATA%\ego-relay\files），不会读取任意路径。
- 实时画面是页面视口截图，不是 Windows 远程桌面；原生登录框/权限提示/文件选择器
  仍需在 Windows 本机或 RDP 里处理。
- 日志在 %LOCALAPPDATA%\ego-relay\connector.log。
- 卸载：powershell -ExecutionPolicy Bypass -File .\uninstall.ps1
