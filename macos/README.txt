ego-relay macOS connector
=========================

这包把远程 macOS 主机上的 ego(lite) 接到家里的 ego-relay。
connector 以当前登录用户的 LaunchAgent 运行，只主动出站到 relay 的 TLS 端口，
不监听入站端口。

安装
----
1. 解压到一个本地目录（不要直接在压缩包里运行）。
2. 确认 ego(lite) 已安装、已完成首次设置并正在运行；`command -v ego-browser`
   应能找到命令（通常在 ~/.local/bin/ego-browser）。
3. 公开构建不含 connector.json：先把 connector.example.json 复制为
   connector.json，填入管理界面签发的 relay_url 和 browser token。
   私用包已经带有 connector.json。
4. 在普通 macOS Terminal 里执行（不要用 sudo）：

     chmod +x install.sh uninstall.sh
     ./install.sh

   若刚由 example 生成配置或还是占位值，脚本会装好 LaunchAgent 但暂不加载；
   填好配置后再运行一次 `./install.sh`。

5. 登录管理界面（https://<relay-host>:8009/），确认对应 browser 显示在线。

服务器地址
----------
connector.json 里的 `relay_url`。例如：

  "relay_url": "https://relay.example.com:8009"

它必须是这台 Mac 能访问到的 relay 公网 TLS 地址，不要填 127.0.0.1。
token 填管理界面里 browser 对应的 browser token，不要用 agent token。

升级已有安装
------------
解压新包后再次运行 `./install.sh`。脚本会先卸载旧 LaunchAgent、替换
~/Library/Application Support/ego-relay/ego-relay，并保留已有的
connector.json（relay_url、token、ego_browser、file_root 不会丢），然后重新加载。
升级后 connector 版本应显示 0.2.0，capabilities 包含 file/live。

如果 connector.log 报找不到 ego-browser：
  - 在 Terminal 里运行：command -v ego-browser
  - 如果找到了，但 LaunchAgent 环境里找不到，编辑：
      ~/Library/Application Support/ego-relay/connector.json
    把 ego_browser 改成 command -v 输出的完整路径。
  - 然后重启 LaunchAgent：
      launchctl kickstart -k gui/$(id -u)/com.ego-relay.connector
  - 也可以重新运行 ./install.sh。

注意
----
- 不要用 root/sudo 运行，也不要把 LaunchAgent 放到系统级目录；ego-browser 的
  正常用户会话权限和浏览器 profile 需要保持。
- LaunchAgent 在用户登录时启动；ego(lite) 必须保持运行，并保持正常的图形登录会话。
- connector 收到的脚本会以当前 macOS 用户权限在 Node 里执行，等价于远程代码执行
  权限。请保管好 connector.json 中的 token。公司电脑请先确认合规要求。
- 安装包里的二进制没有 Apple Developer ID 签名/公证；如果从浏览器下载后被
  Gatekeeper 拦截，请在 Terminal 里确认来源和 SHA-256 后移除该二进制的 quarantine：
      xattr -d com.apple.quarantine ~/Library/Application\ Support/ego-relay/ego-relay
- 文件桥只能访问 file_root（默认 ~/Library/Caches/ego-relay/files），不会读取任意路径。
- 实时画面是页面视口截图，不是 macOS 远程桌面；原生登录框/权限提示/文件选择器
  仍需在 Mac 本机或屏幕共享里处理。
- 日志：
    ~/Library/Application Support/ego-relay/connector.log
    ~/Library/Logs/ego-relay/launchd.out.log
    ~/Library/Logs/ego-relay/launchd.err.log
- 查看 LaunchAgent 状态：
      launchctl print gui/$(id -u)/com.ego-relay.connector
- 卸载：./uninstall.sh（文件桥缓存 ~/Library/Caches/ego-relay/files 会保留）
