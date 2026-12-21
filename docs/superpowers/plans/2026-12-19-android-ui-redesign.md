# Android Interface Redesign Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Rebuild the Android app's screens as four pages (connect, profiles, logs, settings) whose text follows the system language, without changing any behaviour of connecting, profiles, updates or logs.

**Architecture:** A new display-model file turns the connection state into the text and the primary action of the connect page, so that logic is plain Kotlin and can be unit-tested. All screen text moves into two resource files (English and Chinese) with the same keys. The four pages and a full-screen profile editor replace the three current screens; `VpnController`, `ProfilesStore`, `SshipVpnService`, `AppUpdater`, `AppLogs` and `Profile` are not modified.

**Tech Stack:** Kotlin, Jetpack Compose (Material 3, Compose BOM 2024.12.01), Android resources (`values/strings.xml`, `values-zh/strings.xml`), JUnit 4 and Robolectric for unit tests, Gradle, GitHub Actions.

**Design:** `docs/superpowers/specs/2026-12-19-android-ui-redesign.md`.

## Global Constraints

- 连接、重连、地址租约、配置存储、应用更新和日志文件的行为不得修改：`VpnController.kt`、`ProfilesStore.kt`、`SshipVpnService.kt`、`AppUpdater.kt`、`ApkVerifier.kt`、`AppLogs.kt`、`Profile.kt` 和 Go 侧代码不做修改。
- 不新增功能，不删除现有功能。现有的每个操作在新界面里都必须能找到。
- 不新增权限，最低系统版本保持 Android 8.0。
- 所有界面文字放进资源文件；英文在 `values/strings.xml`，中文在 `values-zh/strings.xml`，两套的键必须一一对应。
- 引擎和服务返回的技术错误原文、地址、端口、版本号、配置名称不翻译，原样显示。
- 本机没有 Android 开发环境：Kotlin 代码在本机无法编译和运行。本机能做的检查只有 XML 格式检查；编译、单元测试和静态检查由 Android 工作流在 CI 上完成。
- 本机无法执行的检查必须标记为未验证，不能声称通过。
- 遵守 `AGENTS.md` 的 "Change discipline"。
- 子代理不得推送、合并或创建发布。

## How to work with this plan when nothing compiles locally

The Kotlin in this plan was written without being compiled. When a step says "run" and the command needs the Android SDK, do not run it and do not install tools: mark the check as not verified in the report. The controller pushes the branch after a group of tasks and reads the Android workflow result; a compile error is fixed in the file the workflow names. Keep each task's change small and consistent with the names this plan defines, so that a compile error is easy to locate.

Names used throughout:

- Resource access: `org.jetbrains.android.R` is not used here. The app's resources are reached as `R.string.<name>` with `import dev.sship.app.R`.
- Compose string: `stringResource(R.string.<name>)`; with arguments: `stringResource(R.string.duration_minutes, n)`.
- Package of new UI code: `dev.sship.app.ui.connect`, `dev.sship.app.ui.profiles`, `dev.sship.app.ui.logs`, `dev.sship.app.ui.settings`, `dev.sship.app.ui.common`, `dev.sship.app.ui.theme`.

---

### Task 1: Text resources in English and Chinese

**Files:**
- Modify: `android/app/src/main/res/values/strings.xml` (replace content)
- Create: `android/app/src/main/res/values-zh/strings.xml`
- Test: `android/app/src/test/java/dev/sship/app/StringResourcesTest.kt` (create)

**Interfaces:**
- Consumes: nothing.
- Produces (used by every later task): the string keys listed below, reachable as `R.string.<key>`.

- [ ] **Step 1: Write the test that fails first**

Create `android/app/src/test/java/dev/sship/app/StringResourcesTest.kt`:

```kotlin
package dev.sship.app

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.w3c.dom.Element
import java.io.File
import javax.xml.parsers.DocumentBuilderFactory

/** Checks that the English and Chinese string files define the same keys. */
class StringResourcesTest {

    private val resDir = File("src/main/res")
    private val placeholder = Regex("%\\d+\\$[sd]")

    private fun strings(file: File): Map<String, String> {
        val document = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
        val nodes = document.getElementsByTagName("string")
        val result = mutableMapOf<String, String>()
        for (i in 0 until nodes.length) {
            val element = nodes.item(i) as Element
            assertTrue("duplicate key ${element.getAttribute("name")}", element.getAttribute("name") !in result)
            result[element.getAttribute("name")] = element.textContent
        }
        return result
    }

    @Test
    fun `english and chinese define the same keys`() {
        val english = strings(File(resDir, "values/strings.xml"))
        val chinese = strings(File(resDir, "values-zh/strings.xml"))
        assertEquals("keys missing from the Chinese file", emptySet<String>(), english.keys - chinese.keys)
        assertEquals("keys missing from the English file", emptySet<String>(), chinese.keys - english.keys)
        assertTrue("no strings defined", english.size > 50)
    }

    @Test
    fun `no string is empty or blank`() {
        for (file in listOf(File(resDir, "values/strings.xml"), File(resDir, "values-zh/strings.xml"))) {
            for ((key, value) in strings(file)) {
                assertTrue("$key is empty in ${file.parentFile.name}", value.isNotBlank())
            }
        }
    }

    @Test
    fun `placeholders match in both languages`() {
        val english = strings(File(resDir, "values/strings.xml"))
        val chinese = strings(File(resDir, "values-zh/strings.xml"))
        for (key in english.keys) {
            val expected = placeholder.findAll(english.getValue(key)).map { it.value }.sorted().toList()
            val actual = placeholder.findAll(chinese.getValue(key)).map { it.value }.sorted().toList()
            assertEquals("placeholders of $key differ", expected, actual)
        }
    }
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `cd android && gradle testDebugUnitTest --tests 'dev.sship.app.StringResourcesTest'`
Expected: FAIL (`values-zh/strings.xml` does not exist). This command needs the Android SDK; on this machine it cannot run. Mark it as not verified and continue.

- [ ] **Step 3: Replace the English strings**

Replace the content of `android/app/src/main/res/values/strings.xml` with:

```xml
<?xml version="1.0" encoding="utf-8"?>
<resources>
    <string name="app_name">sship</string>

    <!-- Navigation -->
    <string name="nav_connect">Connect</string>
    <string name="nav_profiles">Profiles</string>
    <string name="nav_logs">Logs</string>
    <string name="nav_settings">Settings</string>

    <!-- Common -->
    <string name="back">Back</string>
    <string name="cancel">Cancel</string>
    <string name="confirm">Confirm</string>
    <string name="not_now">Not now</string>
    <string name="copy">Copy</string>
    <string name="share">Share</string>
    <string name="delete">Delete</string>
    <string name="copied">Copied</string>

    <!-- Connect page -->
    <string name="current_profile">Current profile</string>
    <string name="switch_profile">Switch</string>
    <string name="status_disconnected">Not connected</string>
    <string name="status_connected">Connected</string>
    <string name="status_connecting">Connecting…</string>
    <string name="status_reconnecting">Reconnecting</string>
    <string name="status_failed">Connection failed</string>
    <string name="detail_profile">Profile: %1$s</string>
    <string name="detail_reconnect_attempt">Attempt %1$d</string>
    <string name="duration_minutes">%1$d min connected</string>
    <string name="duration_hours">%1$d h %2$d min connected</string>
    <string name="connect">Connect</string>
    <string name="disconnect">Disconnect</string>
    <string name="retry">Retry</string>
    <string name="no_profile_hint">Add a profile to connect.</string>
    <string name="no_profile_action">Add profile</string>
    <string name="warning_version_title">Server version incompatible</string>
    <string name="warning_dns_title">Name resolution not working</string>
    <string name="warning_peer_title">Address sharing error</string>
    <string name="warning_more">More issues</string>
    <string name="action_view_logs">View logs</string>
    <string name="action_update_app">Update app</string>
    <string name="action_reset_address">Reset address</string>
    <string name="local_address">Local address</string>
    <string name="reset">Reset</string>
    <string name="reset_address_title">Reset the local address?</string>
    <string name="reset_address_text">A new address will be assigned. Addresses saved on other devices will stop working.</string>

    <!-- Profiles page -->
    <string name="profile_new">New profile</string>
    <string name="profile_edit">Edit profile</string>
    <string name="profile_in_use">In use</string>
    <string name="profile_subtitle">%1$s · %2$s</string>
    <string name="profile_server_user">%1$s@%2$s</string>
    <string name="delete_profile_title">Delete this profile?</string>
    <string name="delete_profile_text">%1$s will be deleted. This cannot be undone.</string>
    <string name="could_not_save_profile">Could not save the profile</string>
    <string name="could_not_select_profile">Could not switch profile</string>
    <string name="could_not_delete_profile">Could not delete the profile</string>
    <string name="group_server">Server</string>
    <string name="group_connection">Connection</string>
    <string name="group_advanced">Advanced</string>
    <string name="field_name">Name (optional)</string>
    <string name="field_name_hint">Shown instead of the server address</string>
    <string name="field_address">Server address</string>
    <string name="field_address_hint">host:22</string>
    <string name="field_port">sship server port</string>
    <string name="error_port">Port must be between 1 and 65535</string>
    <string name="error_address">Server address is required</string>
    <string name="error_user">User is required</string>
    <string name="field_user">User</string>
    <string name="field_password">Password</string>
    <string name="login_method">Sign-in method</string>
    <string name="login_password">Password</string>
    <string name="login_key">Key</string>
    <string name="import_key">Import key file</string>
    <string name="importing">Importing…</string>
    <string name="key_file_name">Key: %1$s</string>
    <string name="pinned_host_key">Pinned SSH host key: %1$s</string>
    <string name="clear_pin">Clear</string>
    <string name="field_mode">Mode</string>
    <string name="mode_all_traffic">All traffic</string>
    <string name="mode_rules">Rules</string>
    <string name="mode_all_traffic_desc">All traffic goes through the SSH server</string>
    <string name="mode_rules_desc">Each destination follows the rules: DIRECT bypasses the tunnel, everything else goes through it</string>
    <string name="pac_field">Rules URL or file path</string>
    <string name="pac_field_hint">https URL or imported file path</string>
    <string name="import_pac">Import rules file</string>
    <string name="excluded_apps">Apps that bypass the VPN (%1$d)</string>
    <string name="ip_dual">IPv4 and IPv6</string>
    <string name="ip_ipv4_only">IPv4 only</string>
    <string name="ip_ipv6_only">IPv6 only</string>
    <string name="auto_install_server">Install the server on the remote host if absent</string>
    <string name="peer_sharing">Let other devices reach this device through its local address</string>
    <string name="could_not_import_key">Could not import the key file</string>
    <string name="could_not_import_pac">Could not import the rules file</string>
    <string name="save">Save</string>
    <string name="saving">Saving…</string>
    <string name="unsaved_title">Unsaved changes</string>
    <string name="unsaved_text">Your changes will be lost if you leave.</string>
    <string name="discard_changes">Discard changes</string>
    <string name="keep_editing">Keep editing</string>

    <!-- Logs page -->
    <string name="log_level">Log level</string>
    <string name="share_logs_title">Share sship logs</string>
    <string name="share_logs_subject">sship logs</string>
    <string name="jump_to_latest">Jump to latest</string>
    <string name="log_empty">No logs yet</string>
    <string name="more">More</string>

    <!-- Settings page -->
    <string name="app_update">App update</string>
    <string name="version">Version %1$s</string>
    <string name="check_update">Check for updates</string>
    <string name="install_update">Install update</string>
    <string name="download_and_install">Download and install</string>
    <string name="up_to_date">You are up to date (%1$s)</string>
    <string name="update_available_title">Update available</string>
    <string name="update_available_text">sship %1$s is available (installed %2$s).\n\nInstalling the update interrupts the VPN connection.</string>
    <string name="checking">Checking…</string>
    <string name="downloading">Downloading…</string>
    <string name="update_failed">Update failed: %1$s</string>
    <string name="update_check_failed">Update check failed: %1$s</string>
    <string name="update_installed">Update installed</string>
    <string name="update_not_installed">The update was not installed. The current app is unchanged.</string>
    <string name="installer_unavailable">Cannot start the system installer. The current app is unchanged.</string>
    <string name="install_permission_granted">Install permission granted. Tap Install update.</string>
    <string name="install_permission_required">Allow sship to install apps in Android Settings, then tap Install update.</string>
    <string name="saved_logs">Saved log files</string>
    <string name="saved_logs_count">Files: %1$d</string>
    <string name="saved_logs_empty">No saved log files</string>
    <string name="delete_log_title">Delete this log file?</string>
    <string name="delete_log_text">%1$s will be deleted. This cannot be undone.</string>
    <string name="always_on_vpn">Always-on VPN</string>
    <string name="open_system_settings">Open system settings</string>
    <string name="about">About</string>
    <string name="project_homepage">Project homepage</string>

    <!-- Shared components -->
    <string name="search_apps">Search apps</string>
    <string name="ip_version">IP version</string>
</resources>
```

- [ ] **Step 4: Add the Chinese strings**

Create `android/app/src/main/res/values-zh/strings.xml` with exactly the same keys in the same order:

```xml
<?xml version="1.0" encoding="utf-8"?>
<resources>
    <string name="app_name">sship</string>

    <!-- Navigation -->
    <string name="nav_connect">连接</string>
    <string name="nav_profiles">配置</string>
    <string name="nav_logs">日志</string>
    <string name="nav_settings">设置</string>

    <!-- Common -->
    <string name="back">返回</string>
    <string name="cancel">取消</string>
    <string name="confirm">确认</string>
    <string name="not_now">暂不</string>
    <string name="copy">复制</string>
    <string name="share">分享</string>
    <string name="delete">删除</string>
    <string name="copied">已复制</string>

    <!-- Connect page -->
    <string name="current_profile">当前配置</string>
    <string name="switch_profile">切换</string>
    <string name="status_disconnected">未连接</string>
    <string name="status_connected">已连接</string>
    <string name="status_connecting">正在连接…</string>
    <string name="status_reconnecting">正在重连</string>
    <string name="status_failed">连接失败</string>
    <string name="detail_profile">配置：%1$s</string>
    <string name="detail_reconnect_attempt">第 %1$d 次尝试</string>
    <string name="duration_minutes">已连接 %1$d 分钟</string>
    <string name="duration_hours">已连接 %1$d 小时 %2$d 分钟</string>
    <string name="connect">连接</string>
    <string name="disconnect">断开连接</string>
    <string name="retry">重试</string>
    <string name="no_profile_hint">先添加一个配置，再连接。</string>
    <string name="no_profile_action">添加配置</string>
    <string name="warning_version_title">服务器版本不兼容</string>
    <string name="warning_dns_title">无法解析域名</string>
    <string name="warning_peer_title">地址共享出错</string>
    <string name="warning_more">还有其他问题</string>
    <string name="action_view_logs">查看日志</string>
    <string name="action_update_app">更新应用</string>
    <string name="action_reset_address">重置本机地址</string>
    <string name="local_address">本机地址</string>
    <string name="reset">重置</string>
    <string name="reset_address_title">重置本机地址？</string>
    <string name="reset_address_text">重置后会分配新的地址，其他设备保存的旧地址将不能再用。</string>

    <!-- Profiles page -->
    <string name="profile_new">新建配置</string>
    <string name="profile_edit">编辑配置</string>
    <string name="profile_in_use">使用中</string>
    <string name="profile_subtitle">%1$s · %2$s</string>
    <string name="profile_server_user">%1$s@%2$s</string>
    <string name="delete_profile_title">删除这个配置？</string>
    <string name="delete_profile_text">%1$s 将被删除，无法恢复。</string>
    <string name="could_not_save_profile">无法保存配置</string>
    <string name="could_not_select_profile">无法切换配置</string>
    <string name="could_not_delete_profile">无法删除配置</string>
    <string name="group_server">服务器</string>
    <string name="group_connection">连接方式</string>
    <string name="group_advanced">高级</string>
    <string name="field_name">名称（可选）</string>
    <string name="field_name_hint">留空时显示服务器地址</string>
    <string name="field_address">服务器地址</string>
    <string name="field_address_hint">主机名:22</string>
    <string name="field_port">sship 服务器端口</string>
    <string name="error_port">端口必须在 1 到 65535 之间</string>
    <string name="error_address">请填写服务器地址</string>
    <string name="error_user">请填写用户名</string>
    <string name="field_user">用户名</string>
    <string name="field_password">密码</string>
    <string name="login_method">登录方式</string>
    <string name="login_password">密码</string>
    <string name="login_key">密钥</string>
    <string name="import_key">导入密钥文件</string>
    <string name="importing">正在导入…</string>
    <string name="key_file_name">密钥：%1$s</string>
    <string name="pinned_host_key">已固定的主机密钥：%1$s</string>
    <string name="clear_pin">清除</string>
    <string name="field_mode">模式</string>
    <string name="mode_all_traffic">全部流量</string>
    <string name="mode_rules">按规则分流</string>
    <string name="mode_all_traffic_desc">所有流量都经过 SSH 服务器</string>
    <string name="mode_rules_desc">按规则地址决定每个目标是否经过隧道：DIRECT 不经过隧道，其余都经过隧道</string>
    <string name="pac_field">规则地址或文件路径</string>
    <string name="pac_field_hint">https 地址或已导入的文件路径</string>
    <string name="import_pac">导入规则文件</string>
    <string name="excluded_apps">不经过 VPN 的应用（%1$d 个）</string>
    <string name="ip_dual">IPv4 和 IPv6</string>
    <string name="ip_ipv4_only">仅 IPv4</string>
    <string name="ip_ipv6_only">仅 IPv6</string>
    <string name="auto_install_server">服务器上没有 sship 时自动安装</string>
    <string name="peer_sharing">允许其他设备通过本机地址访问</string>
    <string name="could_not_import_key">无法导入密钥文件</string>
    <string name="could_not_import_pac">无法导入规则文件</string>
    <string name="save">保存</string>
    <string name="saving">正在保存…</string>
    <string name="unsaved_title">有未保存的修改</string>
    <string name="unsaved_text">离开后这次的修改会丢失。</string>
    <string name="discard_changes">放弃修改</string>
    <string name="keep_editing">继续编辑</string>

    <!-- Logs page -->
    <string name="log_level">日志级别</string>
    <string name="share_logs_title">分享 sship 日志</string>
    <string name="share_logs_subject">sship 日志</string>
    <string name="jump_to_latest">回到最新</string>
    <string name="log_empty">还没有日志</string>
    <string name="more">更多</string>

    <!-- Settings page -->
    <string name="app_update">应用更新</string>
    <string name="version">版本 %1$s</string>
    <string name="check_update">检查更新</string>
    <string name="install_update">安装更新</string>
    <string name="download_and_install">下载并安装</string>
    <string name="up_to_date">已是最新版本（%1$s）</string>
    <string name="update_available_title">有新版本</string>
    <string name="update_available_text">sship %1$s 可用（已安装 %2$s）。\n\n安装更新会中断 VPN 连接。</string>
    <string name="checking">正在检查…</string>
    <string name="downloading">正在下载…</string>
    <string name="update_failed">更新失败：%1$s</string>
    <string name="update_check_failed">检查更新失败：%1$s</string>
    <string name="update_installed">更新已安装</string>
    <string name="update_not_installed">更新没有安装，当前应用未改变。</string>
    <string name="installer_unavailable">无法启动系统安装器，当前应用未改变。</string>
    <string name="install_permission_granted">已允许安装，请点击“安装更新”。</string>
    <string name="install_permission_required">请在系统设置里允许 sship 安装应用，再回来点击“安装更新”。</string>
    <string name="saved_logs">已保存的日志</string>
    <string name="saved_logs_count">%1$d 个文件</string>
    <string name="saved_logs_empty">没有已保存的日志文件</string>
    <string name="delete_log_title">删除这个日志文件？</string>
    <string name="delete_log_text">%1$s 将被删除，无法恢复。</string>
    <string name="always_on_vpn">始终开启的 VPN</string>
    <string name="open_system_settings">打开系统设置</string>
    <string name="about">关于</string>
    <string name="project_homepage">项目主页</string>

    <!-- Shared components -->
    <string name="search_apps">搜索应用</string>
    <string name="ip_version">IP 版本</string>
</resources>
```

- [ ] **Step 5: Check what can be checked here**

Run (from the repository root):

```bash
python3 - <<'EOF'
import xml.etree.ElementTree as ET
en = {e.get("name"): e.text or "" for e in ET.parse("android/app/src/main/res/values/strings.xml").getroot()}
zh = {e.get("name"): e.text or "" for e in ET.parse("android/app/src/main/res/values-zh/strings.xml").getroot()}
print("english keys:", len(en), "chinese keys:", len(zh))
print("only in english:", sorted(en.keys() - zh.keys()))
print("only in chinese:", sorted(zh.keys() - en.keys()))
print("empty:", sorted(k for k, v in list(en.items()) + list(zh.items()) if not v.strip()))
EOF
```

Expected: the same number of keys in both files, `only in english: []`, `only in chinese: []`, `empty: []`.

- [ ] **Step 6: Commit**

```bash
git add android/app/src/main/res/values/strings.xml android/app/src/main/res/values-zh/strings.xml android/app/src/test/java/dev/sship/app/StringResourcesTest.kt
git commit -m "feat(android): add English and Chinese text resources"
```

---

### Task 2: Connect page display model

The connect page shows a status, a detail line, one main button and a list of problems. This task turns the connection state into those pieces with plain functions, so the logic has unit tests and the composable only renders.

**Files:**
- Create: `android/app/src/main/java/dev/sship/app/ui/connect/ConnectDisplay.kt`
- Test: `android/app/src/test/java/dev/sship/app/ui/connect/ConnectDisplayTest.kt` (create)

**Interfaces:**
- Consumes: `VpnState` (`dev.sship.app.VpnState`), the string keys from Task 1.
- Produces (used by Task 4):
  - `enum class PrimaryAction { CONNECT, CANCEL, DISCONNECT, RETRY }`
  - `sealed interface ConnectDetail` with `Profile(name)`, `Attempt(number)`, `Minutes(count)`, `Hours(hours, minutes)`, `Reason(text)`
  - `data class ConnectWarning(titleRes: Int, body: String, action: WarningAction)`
  - `enum class WarningAction { VIEW_LOGS, UPDATE_APP, RESET_ADDRESS }`
  - `data class ConnectView(titleRes: Int, detail: ConnectDetail?, action: PrimaryAction, actionEnabled: Boolean, warnings: List<ConnectWarning>, moreWarnings: Int, localAddress: String?, canResetAddress: Boolean)`
  - `fun connectView(state: VpnState, nowMillis: Long, hasProfile: Boolean): ConnectView`
  - `fun connectedDuration(nowMillis: Long, sinceMillis: Long): ConnectDetail?`

- [ ] **Step 1: Write the failing tests**

Create `android/app/src/test/java/dev/sship/app/ui/connect/ConnectDisplayTest.kt`:

```kotlin
package dev.sship.app.ui.connect

import dev.sship.app.R
import dev.sship.app.VpnState
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ConnectDisplayTest {

    private val now = 1_000_000_000L
    private val minute = 60_000L

    @Test
    fun `disconnected offers connect`() {
        val view = connectView(VpnState.Disconnected, now, hasProfile = true)
        assertEquals(R.string.status_disconnected, view.titleRes)
        assertEquals(PrimaryAction.CONNECT, view.action)
        assertTrue(view.actionEnabled)
        assertNull(view.detail)
        assertTrue(view.warnings.isEmpty())
        assertNull(view.localAddress)
    }

    @Test
    fun `without a profile the connect button is disabled`() {
        val view = connectView(VpnState.Disconnected, now, hasProfile = false)
        assertEquals(PrimaryAction.CONNECT, view.action)
        assertFalse(view.actionEnabled)
    }

    @Test
    fun `connecting offers cancel`() {
        for (state in listOf(VpnState.Preparing("work"), VpnState.Connecting("work"))) {
            val view = connectView(state, now, hasProfile = true)
            assertEquals(R.string.status_connecting, view.titleRes)
            assertEquals(ConnectDetail.Profile("work"), view.detail)
            assertEquals(PrimaryAction.CANCEL, view.action)
        }
    }

    @Test
    fun `connected offers disconnect and shows the address`() {
        val state = VpnState.Connected(profileName = "work", since = now - 5 * minute, peerAddress = "198.19.0.2")
        val view = connectView(state, now, hasProfile = true)
        assertEquals(R.string.status_connected, view.titleRes)
        assertEquals(ConnectDetail.Minutes(5), view.detail)
        assertEquals(PrimaryAction.DISCONNECT, view.action)
        assertEquals("198.19.0.2", view.localAddress)
    }

    @Test
    fun `duration uses minutes up to 59 and hours from one hour`() {
        assertEquals(ConnectDetail.Minutes(0), connectedDuration(now, now - 1))
        assertEquals(ConnectDetail.Minutes(59), connectedDuration(now, now - 60 * minute + 1))
        assertEquals(ConnectDetail.Hours(1, 0), connectedDuration(now, now - 60 * minute))
        assertEquals(ConnectDetail.Hours(2, 5), connectedDuration(now, now - 125 * minute))
    }

    @Test
    fun `a clock before the connect time shows zero`() {
        assertEquals(ConnectDetail.Minutes(0), connectedDuration(now, now + minute))
    }

    @Test
    fun `reconnecting shows the attempt`() {
        val view = connectView(VpnState.Reconnecting("work", 3), now, hasProfile = true)
        assertEquals(R.string.status_reconnecting, view.titleRes)
        assertEquals(ConnectDetail.Attempt(3), view.detail)
        assertEquals(PrimaryAction.DISCONNECT, view.action)
    }

    @Test
    fun `failed offers retry and shows the reason unchanged`() {
        val view = connectView(VpnState.Failed("ssh: handshake failed"), now, hasProfile = true)
        assertEquals(R.string.status_failed, view.titleRes)
        assertEquals(ConnectDetail.Reason("ssh: handshake failed"), view.detail)
        assertEquals(PrimaryAction.RETRY, view.action)
    }

    @Test
    fun `warnings keep their order and only two are listed`() {
        val state = VpnState.Connected(
            profileName = "work",
            since = now,
            peerError = "server rejected the address",
            compatibilityWarning = "Upgrade the server",
            connectivityWarning = "names cannot be resolved",
            peerErrorResettable = true,
        )
        val view = connectView(state, now, hasProfile = true)
        assertEquals(
            listOf(WarningAction.UPDATE_APP, WarningAction.VIEW_LOGS),
            view.warnings.map { it.action },
        )
        assertEquals(2, view.warnings.size)
        assertEquals(1, view.moreWarnings)
        assertEquals("Upgrade the server", view.warnings[0].body)
        assertTrue(view.canResetAddress)
    }

    @Test
    fun `a peer error that a reset cannot fix leads to the logs`() {
        val state = VpnState.Connected(profileName = "work", since = now, peerError = "stale lease")
        val view = connectView(state, now, hasProfile = true)
        assertEquals(WarningAction.VIEW_LOGS, view.warnings.single().action)
        assertFalse(view.canResetAddress)
    }
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `cd android && gradle testDebugUnitTest --tests 'dev.sship.app.ui.connect.ConnectDisplayTest'`
Expected: FAIL to compile (`connectView` is undefined). This needs the Android SDK; on this machine it cannot run. Mark it as not verified and continue.

- [ ] **Step 3: Implement the display model**

Create `android/app/src/main/java/dev/sship/app/ui/connect/ConnectDisplay.kt`:

```kotlin
package dev.sship.app.ui.connect

import dev.sship.app.R
import dev.sship.app.VpnState

/** What the one main button of the connect page does. */
enum class PrimaryAction { CONNECT, CANCEL, DISCONNECT, RETRY }

/** The small line under the status. Text that is not a resource is shown as it is. */
sealed interface ConnectDetail {
    data class Profile(val name: String) : ConnectDetail
    data class Attempt(val number: Int) : ConnectDetail
    data class Minutes(val count: Long) : ConnectDetail
    data class Hours(val hours: Long, val minutes: Long) : ConnectDetail
    data class Reason(val text: String) : ConnectDetail
}

/** Where the button of a problem leads. */
enum class WarningAction { VIEW_LOGS, UPDATE_APP, RESET_ADDRESS }

/** One problem on the connect page. The body is the technical text from the engine. */
data class ConnectWarning(
    val titleRes: Int,
    val body: String,
    val action: WarningAction,
)

/** Everything the connect page shows, derived from the connection state. */
data class ConnectView(
    val titleRes: Int,
    val detail: ConnectDetail?,
    val action: PrimaryAction,
    val actionEnabled: Boolean,
    val warnings: List<ConnectWarning>,
    val moreWarnings: Int,
    val localAddress: String?,
    val canResetAddress: Boolean,
)

/** The largest number of problems listed on the page. */
const val MAX_LISTED_WARNINGS = 2

/**
 * Turns the connection state into what the page shows. [nowMillis] is passed
 * in so that the duration can be tested with a fixed time.
 */
fun connectView(state: VpnState, nowMillis: Long, hasProfile: Boolean): ConnectView {
    val (titleRes, action) = when (state) {
        VpnState.Disconnected -> R.string.status_disconnected to PrimaryAction.CONNECT
        is VpnState.Preparing, is VpnState.Connecting -> R.string.status_connecting to PrimaryAction.CANCEL
        is VpnState.Connected -> R.string.status_connected to PrimaryAction.DISCONNECT
        is VpnState.Reconnecting -> R.string.status_reconnecting to PrimaryAction.DISCONNECT
        is VpnState.Failed -> R.string.status_failed to PrimaryAction.RETRY
    }
    val detail = when (state) {
        is VpnState.Preparing -> ConnectDetail.Profile(state.profileName)
        is VpnState.Connecting -> ConnectDetail.Profile(state.profileName)
        is VpnState.Connected -> connectedDuration(nowMillis, state.since)
        is VpnState.Reconnecting -> ConnectDetail.Attempt(state.attempt)
        is VpnState.Failed -> ConnectDetail.Reason(state.reason)
        VpnState.Disconnected -> null
    }
    val connected = state as? VpnState.Connected
    val warnings = buildList {
        connected?.compatibilityWarning?.let {
            add(ConnectWarning(R.string.warning_version_title, it, WarningAction.UPDATE_APP))
        }
        connected?.connectivityWarning?.let {
            add(ConnectWarning(R.string.warning_dns_title, it, WarningAction.VIEW_LOGS))
        }
        connected?.peerError?.let { error ->
            val action = if (connected.peerErrorResettable) WarningAction.RESET_ADDRESS else WarningAction.VIEW_LOGS
            add(ConnectWarning(R.string.warning_peer_title, error, action))
        }
    }
    // Only a profile can be connected, and a failed attempt leaves nothing to retry without one.
    val canAct = when (state) {
        VpnState.Disconnected, is VpnState.Failed -> hasProfile
        else -> true
    }
    return ConnectView(
        titleRes = titleRes,
        detail = detail,
        action = action,
        actionEnabled = canAct,
        warnings = warnings.take(MAX_LISTED_WARNINGS),
        moreWarnings = (warnings.size - MAX_LISTED_WARNINGS).coerceAtLeast(0),
        localAddress = connected?.peerAddress,
        canResetAddress = connected?.peerErrorResettable == true,
    )
}

/** Time since the connection was established, in minutes or in hours and minutes. */
fun connectedDuration(nowMillis: Long, sinceMillis: Long): ConnectDetail? {
    val minutes = ((nowMillis - sinceMillis) / 60_000L).coerceAtLeast(0L)
    return if (minutes < 60) {
        ConnectDetail.Minutes(minutes)
    } else {
        ConnectDetail.Hours(minutes / 60, minutes % 60)
    }
}
```

- [ ] **Step 4: Run the tests**

Run: `cd android && gradle testDebugUnitTest --tests 'dev.sship.app.ui.connect.ConnectDisplayTest'`
Expected: PASS (10 tests). Needs the Android SDK; mark as not verified on this machine.

- [ ] **Step 5: Commit**

```bash
git add android/app/src/main/java/dev/sship/app/ui/connect/ConnectDisplay.kt android/app/src/test/java/dev/sship/app/ui/connect/ConnectDisplayTest.kt
git commit -m "feat(android): derive the connect page from the connection state"
```

---

### Task 3: Theme, routes and shared building blocks

**Files:**
- Create: `android/app/src/main/java/dev/sship/app/ui/theme/Theme.kt`
- Create: `android/app/src/main/java/dev/sship/app/ui/common/Routes.kt`
- Create: `android/app/src/main/java/dev/sship/app/ui/common/Components.kt`

**Interfaces:**
- Consumes: string keys from Task 1.
- Produces (used by Tasks 4 to 7):
  - `@Composable fun SshipTheme(darkTheme: Boolean = isSystemInDarkTheme(), content: @Composable () -> Unit)` in `dev.sship.app.ui.theme`
  - `object Routes` in `dev.sship.app.ui.common` with `CONNECT = "connect"`, `PROFILES = "profiles"`, `LOGS = "logs"`, `SETTINGS = "settings"`, `PROFILE_EDITOR = "profile/{mode}/{id}"` and `fun profileEditor(mode: EditorMode, id: String): String`
  - `enum class EditorMode { NEW, EDIT }`
  - `@Composable fun GroupTitle(text: String, modifier: Modifier = Modifier)`
  - `@Composable fun SettingRow(title: String, onClick: () -> Unit, modifier: Modifier = Modifier, supporting: String? = null, trailing: (@Composable () -> Unit)? = null)` (pass `supporting` and `trailing` as named arguments)
  - `@Composable fun PageScaffold(snackbarHostState: SnackbarHostState, content: @Composable (PaddingValues) -> Unit)`

- [ ] **Step 1: Create the theme**

Create `android/app/src/main/java/dev/sship/app/ui/theme/Theme.kt`:

```kotlin
package dev.sship.app.ui.theme

import android.os.Build
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.dynamicDarkColorScheme
import androidx.compose.material3.dynamicLightColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.platform.LocalContext

/**
 * The app's theme: the Material 3 colours of the wallpaper on Android 12 and
 * later, the default Material 3 colours otherwise, following the system's
 * light or dark setting.
 */
@Composable
fun SshipTheme(
    darkTheme: Boolean = isSystemInDarkTheme(),
    content: @Composable () -> Unit,
) {
    val context = LocalContext.current
    val colorScheme = when {
        Build.VERSION.SDK_INT >= Build.VERSION_CODES.S ->
            if (darkTheme) dynamicDarkColorScheme(context) else dynamicLightColorScheme(context)
        darkTheme -> darkColorScheme()
        else -> lightColorScheme()
    }
    MaterialTheme(colorScheme = colorScheme, content = content)
}
```

- [ ] **Step 2: Create the routes**

Create `android/app/src/main/java/dev/sship/app/ui/common/Routes.kt`:

```kotlin
package dev.sship.app.ui.common

/** Route names. They never change with the display language. */
object Routes {
    const val CONNECT = "connect"
    const val PROFILES = "profiles"
    const val LOGS = "logs"
    const val SETTINGS = "settings"
    const val PROFILE_EDITOR = "profile/{mode}/{id}"

    /**
     * Route of the profile editor. [id] must not be empty: a new profile gets
     * its id before the editor is opened.
     */
    fun profileEditor(mode: EditorMode, id: String): String =
        "profile/${mode.name.lowercase()}/${android.net.Uri.encode(id)}"
}

/** Whether the profile editor edits an existing profile or creates one. */
enum class EditorMode { NEW, EDIT }
```

- [ ] **Step 3: Create the shared building blocks**

Create `android/app/src/main/java/dev/sship/app/ui/common/Components.kt`:

```kotlin
package dev.sship.app.ui.common

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp

/** The page's own area for messages at the bottom. Pages live inside the app's scaffold. */
@Composable
fun PageScaffold(
    snackbarHostState: SnackbarHostState,
    content: @Composable (androidx.compose.foundation.layout.PaddingValues) -> Unit,
) {
    Scaffold(
        containerColor = MaterialTheme.colorScheme.background,
        snackbarHost = { SnackbarHost(snackbarHostState) },
    ) { padding -> content(padding) }
}

/** A small grey title above a group of items. */
@Composable
fun GroupTitle(text: String, modifier: Modifier = Modifier) {
    Text(
        text = text,
        style = MaterialTheme.typography.labelMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = modifier.padding(start = 16.dp, top = 20.dp, bottom = 6.dp),
    )
}

/** A row with a title, an optional second line, an optional trailing element and a click action. */
@Composable
fun SettingRow(
    title: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    supporting: String? = null,
    trailing: (@Composable () -> Unit)? = null,
) {
    Row(
        modifier = modifier
            .fillMaxWidth()
            .clickable(onClick = onClick)
            .padding(horizontal = 16.dp, vertical = 14.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Column(modifier = Modifier.weight(1f)) {
            Text(text = title, style = MaterialTheme.typography.bodyLarge)
            if (supporting != null) {
                Text(
                    text = supporting,
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
        trailing?.invoke()
    }
}
```

- [ ] **Step 4: Check what can be checked here**

There is no check for Kotlin on this machine. Read the three files once against the names in the Interfaces section and mark them as not compiled.

- [ ] **Step 5: Commit**

```bash
git add android/app/src/main/java/dev/sship/app/ui/theme/Theme.kt android/app/src/main/java/dev/sship/app/ui/common/Routes.kt android/app/src/main/java/dev/sship/app/ui/common/Components.kt
git commit -m "feat(android): add the theme, routes and shared page building blocks"
```

---

### Task 4: Connect page

**Files:**
- Create: `android/app/src/main/java/dev/sship/app/ui/connect/ConnectScreen.kt`

**Interfaces:**
- Consumes: `connectView` and its types from Task 2; `SshipTheme` is applied by the activity (Task 7), not here; `PageScaffold` from Task 3; `VpnController`, `ProfilesStore`, `Profile`, `VpnState` and `dev.sship.mobile.Mobile` as they are today.
- Produces (used by Task 7): `@Composable fun ConnectScreen(openTab: (String) -> Unit)` in `dev.sship.app.ui.connect`.

Background the implementer needs:

- The connection flow with the VPN permission is kept exactly as it is in the current `ui/ConnectScreen.kt` (lines 73–101 there): `VpnService.prepare`, and on a denied permission the log line and the `VpnState.Failed(VPN_CONSENT_GUIDANCE)` state. Copy that logic; do not change it.
- `VpnController.update` and `VPN_CONSENT_GUIDANCE` are `internal` and can be used from the app's own code.
- `ProfilesStore.setCurrent(context, id) { result -> ... }` switches the current profile.
- `VpnController.resetPeerLease(context)` resets the address of the active session.
- The old `ui/ConnectScreen.kt` stays in the tree until Task 7. The new file is in another package, so both can exist.

- [ ] **Step 1: Write the page**

Create `android/app/src/main/java/dev/sship/app/ui/connect/ConnectScreen.kt`:

```kotlin
package dev.sship.app.ui.connect

import android.net.VpnService
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import dev.sship.app.Profile
import dev.sship.app.R
import dev.sship.app.VPN_CONSENT_GUIDANCE
import dev.sship.app.VpnController
import dev.sship.app.VpnState
import dev.sship.app.ui.common.PageScaffold
import dev.sship.app.ui.common.Routes
import dev.sship.mobile.Mobile
import dev.sship.app.ProfilesStore
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import org.json.JSONObject

/**
 * The connect page: the current profile, the status, one main button, the
 * problems that need the user, and the local address of the connection.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ConnectScreen(openTab: (String) -> Unit) {
    val context = LocalContext.current
    val state by VpnController.state.collectAsStateWithLifecycle()
    val profiles by ProfilesStore.profiles.collectAsStateWithLifecycle()
    val currentId by ProfilesStore.currentId.collectAsStateWithLifecycle()
    val current = profiles.firstOrNull { it.id == currentId }
    var now by remember { mutableLongStateOf(System.currentTimeMillis()) }
    LaunchedEffect(state is VpnState.Connected) {
        if (state is VpnState.Connected) {
            while (true) {
                now = System.currentTimeMillis()
                delay(30_000)
            }
        }
    }
    val view = remember(state, now, current != null) { connectView(state, now, current != null) }

    val snackbarHostState = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()
    fun notify(text: String) {
        scope.launch { snackbarHostState.showSnackbar(text) }
    }
    fun notifyRes(res: Int) = notify(context.getString(res))

    // VPN permission request: unchanged from the previous connect page.
    var pendingProfileJson by rememberSaveable { mutableStateOf<String?>(null) }
    // The system VPN consent screen is started for a result, as the old page does.
    val consentLauncher = rememberLauncherForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
        val approved = pendingProfileJson?.let { json ->
            runCatching { Profile.fromJson(JSONObject(json)) }.getOrNull()
        }
        if (result.resultCode == android.app.Activity.RESULT_OK && approved != null) {
            VpnController.connect(context, approved)
        } else {
            Mobile.addLog("app: VPN consent denied")
            VpnController.update(VpnState.Failed(VPN_CONSENT_GUIDANCE))
        }
        pendingProfileJson = null
    }
    fun connectWithConsent(profile: Profile) {
        val prepare = VpnService.prepare(context)
        if (prepare == null) {
            VpnController.connect(context, profile)
        } else {
            pendingProfileJson = profile.toJson().toString()
            consentLauncher.launch(prepare)
        }
    }

    var showProfileSheet by remember { mutableStateOf(false) }
    var showResetDialog by remember { mutableStateOf(false) }
    val clipboard = LocalClipboardManager.current

    PageScaffold(snackbarHostState = snackbarHostState) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState())
                .padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            current?.let { profile ->
                Card(modifier = Modifier.fillMaxWidth().clickable { showProfileSheet = true }) {
                    Row(
                        modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 12.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Column(modifier = Modifier.weight(1f)) {
                            Text(
                                text = stringResource(R.string.current_profile),
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                            Text(text = profile.displayName, style = MaterialTheme.typography.bodyLarge)
                        }
                        Text(
                            text = stringResource(R.string.switch_profile),
                            style = MaterialTheme.typography.labelLarge,
                            color = MaterialTheme.colorScheme.primary,
                        )
                    }
                }
            }

            Column(horizontalAlignment = Alignment.CenterHorizontally, modifier = Modifier.fillMaxWidth()) {
                Text(
                    text = stringResource(view.titleRes),
                    style = MaterialTheme.typography.headlineMedium,
                    fontWeight = FontWeight.SemiBold,
                    color = when (state) {
                        is VpnState.Connected -> MaterialTheme.colorScheme.primary
                        is VpnState.Failed -> MaterialTheme.colorScheme.error
                        else -> MaterialTheme.colorScheme.onSurface
                    },
                )
                detailText(view.detail)?.let {
                    Text(
                        text = it,
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(top = 4.dp),
                    )
                }
            }

            when (view.action) {
                PrimaryAction.CONNECT -> Button(
                    onClick = { current?.let(::connectWithConsent) },
                    enabled = view.actionEnabled && pendingProfileJson == null,
                    modifier = Modifier.fillMaxWidth(),
                ) { Text(stringResource(R.string.connect)) }
                PrimaryAction.RETRY -> Button(
                    onClick = { current?.let(::connectWithConsent) },
                    enabled = view.actionEnabled && pendingProfileJson == null,
                    modifier = Modifier.fillMaxWidth(),
                ) { Text(stringResource(R.string.retry)) }
                PrimaryAction.CANCEL -> OutlinedButton(
                    onClick = { VpnController.disconnect(context) },
                    modifier = Modifier.fillMaxWidth(),
                ) { Text(stringResource(R.string.cancel)) }
                PrimaryAction.DISCONNECT -> OutlinedButton(
                    onClick = { VpnController.disconnect(context) },
                    modifier = Modifier.fillMaxWidth(),
                ) { Text(stringResource(R.string.disconnect)) }
            }
            if (!view.actionEnabled) {
                Column(horizontalAlignment = Alignment.CenterHorizontally, modifier = Modifier.fillMaxWidth()) {
                    Text(
                        text = stringResource(R.string.no_profile_hint),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    TextButton(onClick = { openTab(Routes.PROFILES) }) {
                        Text(stringResource(R.string.no_profile_action))
                    }
                }
            }

            view.warnings.forEach { warning -> WarningCard(warning, openTab, onReset = { showResetDialog = true }) }
            if (view.moreWarnings > 0) {
                TextButton(onClick = { openTab(Routes.LOGS) }, modifier = Modifier.align(Alignment.End)) {
                    Text(stringResource(R.string.warning_more))
                }
            }

            // The row is also shown without an address when a reset can fix an
            // address error, so that the reset stays reachable when the warning
            // is not among the two listed.
            if (view.localAddress != null || view.canResetAddress) {
                val address = view.localAddress
                Card(modifier = Modifier.fillMaxWidth()) {
                    Column(modifier = Modifier.fillMaxWidth().padding(16.dp)) {
                        Text(
                            text = stringResource(R.string.local_address),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        Row(
                            modifier = Modifier.fillMaxWidth().padding(top = 4.dp),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Text(
                                text = address ?: "—",
                                style = MaterialTheme.typography.bodyLarge,
                                modifier = Modifier.weight(1f),
                            )
                            if (address != null) {
                                TextButton(onClick = {
                                    clipboard.setText(AnnotatedString(address))
                                    notifyRes(R.string.copied)
                                }) { Text(stringResource(R.string.copy)) }
                            }
                            TextButton(onClick = { showResetDialog = true }) { Text(stringResource(R.string.reset)) }
                        }
                    }
                }
            }
        }
    }

    if (showProfileSheet) {
        ModalBottomSheet(onDismissRequest = { showProfileSheet = false }) {
            LazyColumn(modifier = Modifier.padding(bottom = 24.dp)) {
                items(profiles, key = { it.id }) { profile ->
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable {
                                ProfilesStore.setCurrent(context, profile.id) { result ->
                                    result.exceptionOrNull()?.let {
                                        notify(context.getString(R.string.could_not_select_profile))
                                    }
                                }
                                showProfileSheet = false
                            }
                            .padding(horizontal = 16.dp, vertical = 14.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Column(modifier = Modifier.weight(1f)) {
                            Text(text = profile.displayName, style = MaterialTheme.typography.bodyLarge)
                            Text(
                                text = profile.addr,
                                style = MaterialTheme.typography.bodyMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                        if (profile.id == currentId) {
                            Text(
                                text = stringResource(R.string.profile_in_use),
                                style = MaterialTheme.typography.labelLarge,
                                color = MaterialTheme.colorScheme.primary,
                            )
                        }
                    }
                }
            }
        }
    }

    if (showResetDialog) {
        AlertDialog(
            onDismissRequest = { showResetDialog = false },
            title = { Text(stringResource(R.string.reset_address_title)) },
            text = { Text(stringResource(R.string.reset_address_text)) },
            confirmButton = {
                TextButton(onClick = {
                    VpnController.resetPeerLease(context)
                    showResetDialog = false
                }) { Text(stringResource(R.string.confirm)) }
            },
            dismissButton = {
                TextButton(onClick = { showResetDialog = false }) { Text(stringResource(R.string.not_now)) }
            },
        )
    }
}

/** The text under the status. Technical text is shown as it is. */
@Composable
private fun detailText(detail: ConnectDetail?): String? = when (detail) {
    null -> null
    is ConnectDetail.Profile -> stringResource(R.string.detail_profile, detail.name)
    is ConnectDetail.Attempt -> stringResource(R.string.detail_reconnect_attempt, detail.number)
    is ConnectDetail.Minutes -> stringResource(R.string.duration_minutes, detail.count)
    is ConnectDetail.Hours -> stringResource(R.string.duration_hours, detail.hours, detail.minutes)
    is ConnectDetail.Reason -> detail.text
}

/** One problem with a coloured bar on the left and a place to act on it. */
@Composable
private fun WarningCard(
    warning: ConnectWarning,
    openTab: (String) -> Unit,
    onReset: () -> Unit,
) {
    val colour = MaterialTheme.colorScheme.error
    Card(modifier = Modifier.fillMaxWidth()) {
        Row(modifier = Modifier.fillMaxWidth().heightIn(min = 56.dp)) {
            Box(modifier = Modifier.width(4.dp).heightIn(min = 56.dp).background(colour))
            Column(modifier = Modifier.weight(1f).padding(horizontal = 12.dp, vertical = 10.dp)) {
                Text(text = stringResource(warning.titleRes), style = MaterialTheme.typography.titleSmall)
                Text(
                    text = warning.body,
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            TextButton(
                onClick = {
                    when (warning.action) {
                        WarningAction.VIEW_LOGS -> openTab(Routes.LOGS)
                        WarningAction.UPDATE_APP -> openTab(Routes.SETTINGS)
                        WarningAction.RESET_ADDRESS -> onReset()
                    }
                },
            ) { Text(stringResource(actionLabel(warning.action))) }
        }
    }
}

private fun actionLabel(action: WarningAction): Int = when (action) {
    WarningAction.VIEW_LOGS -> R.string.action_view_logs
    WarningAction.UPDATE_APP -> R.string.action_update_app
    WarningAction.RESET_ADDRESS -> R.string.action_reset_address
}
```

- [ ] **Step 2: Check what can be checked here**

There is no check for Kotlin on this machine. Re-read the file once for these points and mark it as not compiled:

- Every `stringResource(R.string.…)` key exists in `values/strings.xml` (compare with the list in Task 1).
- No English text is left as a literal, apart from the log line `"app: VPN consent denied"` and the technical texts that come from the engine.
- Each button calls the same function as the old page: connect and retry → `connectWithConsent`, cancel and disconnect → `VpnController.disconnect`, reset → `VpnController.resetPeerLease`, copy → the clipboard.

- [ ] **Step 3: Commit**

```bash
git add android/app/src/main/java/dev/sship/app/ui/connect/ConnectScreen.kt
git commit -m "feat(android): add the connect page"
```

---

### Task 5: Profiles page and the profile editor

**Files:**
- Move: `android/app/src/main/java/dev/sship/app/ui/AppPicker.kt` and `StackSelector.kt` to `android/app/src/main/java/dev/sship/app/ui/common/` (package `dev.sship.app.ui.common`)
- Modify: `android/app/src/main/java/dev/sship/app/ui/ProfilesScreen.kt` (add two imports only; the file is deleted in Task 7)
- Create: `android/app/src/main/java/dev/sship/app/ui/profiles/ProfilesScreen.kt`
- Create: `android/app/src/main/java/dev/ssship/app/ui/profiles/ProfileEditorScreen.kt`
- Create: `android/app/src/main/java/dev/sship/app/ui/profiles/ProfileImports.kt`

**Interfaces:**
- Consumes: `Routes`, `EditorMode`, `PageScaffold`, `GroupTitle` from Task 3; `ProfilesStore`, `Profile` as they are today.
- Produces (used by Task 7):
  - `@Composable fun ProfilesScreen(openEditor: (EditorMode, String) -> Unit)` in `dev.sship.app.ui.profiles`
  - `@Composable fun ProfileEditorScreen(mode: EditorMode, profileId: String, onBack: () -> Unit)` in the same package
  - `dev.sship.app.ui.common.AppPicker` and `dev.sship.app.ui.common.StackSelector`

Background the implementer needs:

- The old `ui/ProfilesScreen.kt` stays in the tree until Task 7. It uses `AppPicker` and `StackSelector` without an import (same package). After the move, add `import dev.sship.app.ui.common.AppPicker` and `import dev.sship.app.ui.common.StackSelector` to it, so it still compiles.
- Profiles and their ids: `Profile.id` is a UUID string. A new profile gets its id when the user taps "New profile"; the editor route carries that id.
- Imported key and PAC files are copied into the app's private storage. If the editor is left without saving, the copies are discarded (`ProfilesStore.discardImportedFile`); after a successful save they are kept. Keep this behaviour.
- `ProfilesStore.add(ctx, profile) { result }`, `ProfilesStore.update(ctx, profile, clearHostKeyPin) { result }` and `ProfilesStore.delete(ctx, id) { result }` report through a `Result<Unit>`.

- [ ] **Step 1: Move the two shared pickers and use resources**

```bash
git mv android/app/src/main/java/dev/sship/app/ui/AppPicker.kt android/app/src/main/java/dev/sship/app/ui/common/AppPicker.kt
git mv android/app/src/main/java/dev/sship/app/ui/StackSelector.kt android/app/src/main/java/dev/sship/app/ui/common/StackSelector.kt
```

In both moved files change the first line to `package dev.sship.app.ui.common`. Then:

- In `AppPicker.kt` replace `label = { Text("Search apps") }` with `label = { Text(stringResource(dev.sship.app.R.string.search_apps)) }` and add `import androidx.compose.ui.res.stringResource`.
- In `StackSelector.kt` replace the three option labels `"dual"`, `"ipv4 only"`, `"ipv6 only"` with `stringResource(dev.sship.app.R.string.ip_dual)`, `…ip_ipv4_only`, `…ip_ipv6_only`, and the field label `"IP version"` with `stringResource(dev.sship.app.R.string.ip_version)`. Add the same import. Keep the option values (`"dual"`, `"ipv4"`, `"ipv6"`) as they are: they are stored in the profile.
- Add the two imports to the old `ui/ProfilesScreen.kt` named above.

- [ ] **Step 2: Create the import helpers**

The two private functions of the old editor are needed by the new one. Create `android/app/src/main/java/dev/sship/app/ui/profiles/ProfileImports.kt` by copying `importKeyFile`, `importPacFile` and `importDocument` from the old `ui/ProfilesScreen.kt` (lines 556–586) without changes except the package line and `internal` instead of `private`:

```kotlin
package dev.sship.app.ui.profiles

// importKeyFile, importPacFile and importDocument: copy the three functions
// from ui/ProfilesScreen.kt (lines 556-586) here, change `private` to
// `internal`, and keep their bodies and their imports exactly as they are.
```

- [ ] **Step 3: Write the profiles list**

Create `android/app/src/main/java/dev/sship/app/ui/profiles/ProfilesScreen.kt`:

```kotlin
package dev.sship.app.ui.profiles

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.MoreVert
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import dev.sship.app.ProfilesStore
import dev.sship.app.R
import dev.sship.app.ui.common.EditorMode
import dev.sship.app.ui.common.PageScaffold
import java.util.UUID
import kotlinx.coroutines.launch

/** The list of profiles. Tapping one opens the editor. */
@Composable
fun ProfilesScreen(openEditor: (EditorMode, String) -> Unit) {
    val context = LocalContext.current
    val profiles by ProfilesStore.profiles.collectAsStateWithLifecycle()
    val currentId by ProfilesStore.currentId.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()
    var deleting by remember { mutableStateOf<dev.sship.app.Profile?>(null) }

    PageScaffold(snackbarHostState = snackbarHostState) { padding ->
        Column(modifier = Modifier.fillMaxSize().padding(padding).padding(16.dp)) {
            LazyColumn(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(8.dp),
                contentPadding = PaddingValues(bottom = 16.dp),
            ) {
                items(profiles, key = { it.id }) { profile ->
                    ProfileRow(
                        profile = profile,
                        inUse = profile.id == currentId,
                        onOpen = { openEditor(EditorMode.EDIT, profile.id) },
                        onDelete = { deleting = profile },
                    )
                }
            }
            Button(
                onClick = { openEditor(EditorMode.NEW, UUID.randomUUID().toString()) },
                modifier = Modifier.fillMaxWidth(),
            ) { Text(stringResource(R.string.profile_new)) }
        }
    }

    deleting?.let { profile ->
        AlertDialog(
            onDismissRequest = { deleting = null },
            title = { Text(stringResource(R.string.delete_profile_title)) },
            text = { Text(stringResource(R.string.delete_profile_text, profile.displayName)) },
            confirmButton = {
                TextButton(onClick = {
                    ProfilesStore.delete(context, profile.id) { result ->
                        if (result.isFailure) {
                            scope.launch { snackbarHostState.showSnackbar(context.getString(R.string.could_not_delete_profile)) }
                        }
                    }
                    deleting = null
                }) { Text(stringResource(R.string.delete)) }
            },
            dismissButton = {
                TextButton(onClick = { deleting = null }) { Text(stringResource(R.string.cancel)) }
            },
        )
    }
}

@Composable
private fun ProfileRow(
    profile: dev.sship.app.Profile,
    inUse: Boolean,
    onOpen: () -> Unit,
    onDelete: () -> Unit,
) {
    val modeLabel = stringResource(if (profile.mode == "pac") R.string.mode_rules else R.string.mode_all_traffic)
    var menuOpen by remember { mutableStateOf(false) }
    Card(modifier = Modifier.fillMaxWidth().clickable(onClick = onOpen)) {
        Row(
            modifier = Modifier.fillMaxWidth().padding(start = 16.dp, end = 4.dp, top = 6.dp, bottom = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Column(modifier = Modifier.weight(1f)) {
                Text(text = profile.displayName, style = MaterialTheme.typography.bodyLarge)
                Text(
                    text = stringResource(R.string.profile_subtitle, profile.addr, modeLabel),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                if (inUse) {
                    Text(
                        text = stringResource(R.string.profile_in_use),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.primary,
                    )
                }
            }
            IconButton(onClick = { menuOpen = true }) {
                Icon(Icons.Filled.MoreVert, contentDescription = stringResource(R.string.more))
            }
            DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                DropdownMenuItem(
                    text = { Text(stringResource(R.string.delete)) },
                    onClick = {
                        menuOpen = false
                        onDelete()
                    },
                )
            }
        }
    }
}
```

- [ ] **Step 4: Write the profile editor**

Create `android/app/src/main/java/dev/sship/app/ui/profiles/ProfileEditorScreen.kt`:

```kotlin
package dev.sship.app.ui.profiles

import android.net.Uri
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import dev.sship.app.Profile
import dev.sship.app.ProfilesStore
import dev.sship.app.R
import dev.sship.app.ui.common.EditorMode
import dev.sship.app.ui.common.GroupTitle
import dev.sship.app.ui.common.AppPicker
import dev.sship.app.ui.common.StackSelector
import java.io.File
import kotlinx.coroutines.launch

/** What the user has typed or chosen in the editor. */
private data class EditorDraft(
    val name: String,
    val addr: String,
    val port: String,
    val user: String,
    val password: String,
    val keyPath: String,
    val clearPin: Boolean,
    val mode: String,
    val pac: String,
    val stack: String,
    val installServer: Boolean,
    val peerSharing: Boolean,
    val excludedApps: List<String>,
    /** Paths copied into private storage during this editing session. */
    val importedKey: String?,
    val importedPac: String?,
) {
    fun toProfile(base: Profile): Profile = base.copy(
        name = name,
        addr = addr.trim(),
        user = user.trim(),
        password = password,
        keyfilePath = keyPath,
        hostKeyPin = if (clearPin) "" else base.hostKeyPin,
        mode = mode,
        pac = pac.trim(),
        port = port.toIntOrNull() ?: base.port,
        stack = stack,
        installServer = installServer,
        peerSharing = peerSharing,
        excludedApps = excludedApps,
    )

    /** True when saving would change the stored profile. A new profile counts as changed. */
    fun differsFrom(base: Profile, isNew: Boolean): Boolean = isNew ||
        name != base.name || addr != base.addr || user != base.user || password != base.password ||
        keyPath != base.keyfilePath || clearPin || mode != base.mode || pac != base.pac ||
        (port.toIntOrNull() ?: base.port) != base.port || stack != base.stack ||
        installServer != base.installServer || peerSharing != base.peerSharing ||
        excludedApps != base.excludedApps

    companion object {
        fun from(profile: Profile) = EditorDraft(
            name = profile.name,
            addr = profile.addr,
            port = profile.port.toString(),
            user = profile.user,
            password = profile.password,
            keyPath = profile.keyfilePath,
            clearPin = false,
            mode = profile.mode,
            pac = profile.pac,
            stack = profile.stack,
            installServer = profile.installServer,
            peerSharing = profile.peerSharing,
            excludedApps = profile.excludedApps,
            importedKey = null,
            importedPac = null,
        )
    }
}

/**
 * The profile editor: a full page with three groups. Imported files are
 * discarded when the user leaves without saving.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ProfileEditorScreen(mode: EditorMode, profileId: String, onBack: () -> Unit) {
    val context = LocalContext.current
    val profiles by ProfilesStore.profiles.collectAsStateWithLifecycle()
    val existing = profiles.firstOrNull { it.id == profileId }
    val isNew = mode == EditorMode.NEW
    val base = if (isNew) Profile(id = profileId, name = "", addr = "", user = "") else existing

    val snackbarHostState = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()
    var draft by remember(base) { mutableStateOf(base?.let { EditorDraft.from(it) } ?: EditorDraft.from(Profile(id = profileId, name = "", addr = "", user = ""))) }
    var showErrors by remember { mutableStateOf(false) }
    var saving by remember { mutableStateOf(false) }
    var importingKey by remember { mutableStateOf(false) }
    var importingPac by remember { mutableStateOf(false) }
    var importError by remember { mutableStateOf<Int?>(null) }
    var showApps by remember { mutableStateOf(false) }
    var showDiscard by remember { mutableStateOf(false) }
    var committed by remember { mutableStateOf(false) }

    // Leave without saving: drop the files copied during this session.
    DisposableEffect(Unit) {
        onDispose {
            if (!committed) {
                draft.importedKey?.let { ProfilesStore.discardImportedFile(context, it) }
                draft.importedPac?.let { ProfilesStore.discardImportedFile(context, it) }
            }
        }
    }

    val portValid = (draft.port.toIntOrNull() ?: 0) in 1..65535
    val addressValid = draft.addr.isNotBlank()
    val userValid = draft.user.isNotBlank()
    val valid = portValid && addressValid && userValid
    val dirty = base != null && draft.differsFrom(base, isNew)

    fun leave() {
        if (dirty) showDiscard = true else onBack()
    }
    BackHandler(enabled = dirty) { showDiscard = true }

    fun notify(res: Int) {
        scope.launch { snackbarHostState.showSnackbar(context.getString(res)) }
    }

    val keyLauncher = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri: Uri? ->
        if (uri != null) {
            scope.launch {
                importingKey = true
                runCatching { importKeyFile(context, uri) }
                    .onSuccess { file -> draft = draft.copy(keyPath = file.absolutePath, importedKey = file.absolutePath) }
                    .onFailure { importError = R.string.could_not_import_key }
                importingKey = false
            }
        }
    }
    val pacLauncher = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri: Uri? ->
        if (uri != null) {
            scope.launch {
                importingPac = true
                runCatching { importPacFile(context, uri) }
                    .onSuccess { file -> draft = draft.copy(pac = file.absolutePath, importedPac = file.absolutePath) }
                    .onFailure { importError = R.string.could_not_import_pac }
                importingPac = false
            }
        }
    }

    fun save() {
        val profileBase = base ?: return
        showErrors = true
        if (!valid || saving || importingKey || importingPac) return
        val profile = draft.toProfile(profileBase)
        saving = true
        val done: (Result<Unit>) -> Unit = { result ->
            saving = false
            if (result.isSuccess) {
                committed = true
                onBack()
            } else {
                notify(R.string.could_not_save_profile)
            }
        }
        if (isNew) ProfilesStore.add(context, profile, done)
        else ProfilesStore.update(context, profile, draft.clearPin, done)
    }

    Scaffold(snackbarHost = { SnackbarHost(snackbarHostState) }) { padding ->
        Column(modifier = Modifier.fillMaxSize().padding(padding)) {
            TopAppBar(
                title = { Text(stringResource(if (isNew) R.string.profile_new else R.string.profile_edit)) },
                navigationIcon = {
                    IconButton(onClick = { leave() }) {
                        Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = stringResource(R.string.back))
                    }
                },
                actions = {
                    TextButton(onClick = { save() }, enabled = dirty && !saving && !importingKey && !importingPac) {
                        Text(stringResource(if (saving) R.string.saving else R.string.save))
                    }
                },
            )
            Column(
                modifier = Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(16.dp),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                if (base == null) {
                    Text(stringResource(R.string.could_not_save_profile), color = MaterialTheme.colorScheme.error)
                    return@Column
                }

                GroupTitle(stringResource(R.string.group_server), modifier = Modifier.fillMaxWidth())
                OutlinedTextField(
                    value = draft.name,
                    onValueChange = { draft = draft.copy(name = it) },
                    label = { Text(stringResource(R.string.field_name)) },
                    supportingText = { Text(stringResource(R.string.field_name_hint)) },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth(),
                )
                OutlinedTextField(
                    value = draft.addr,
                    onValueChange = { draft = draft.copy(addr = it) },
                    label = { Text(stringResource(R.string.field_address)) },
                    placeholder = { Text(stringResource(R.string.field_address_hint)) },
                    isError = showErrors && !addressValid,
                    supportingText = { if (showErrors && !addressValid) Text(stringResource(R.string.error_address)) },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth(),
                )
                OutlinedTextField(
                    value = draft.port,
                    onValueChange = { text -> draft = draft.copy(port = text.filter { it.isDigit() }.take(5)) },
                    label = { Text(stringResource(R.string.field_port)) },
                    isError = showErrors && !portValid,
                    supportingText = { if (showErrors && !portValid) Text(stringResource(R.string.error_port)) },
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth(),
                )
                OutlinedTextField(
                    value = draft.user,
                    onValueChange = { draft = draft.copy(user = it) },
                    label = { Text(stringResource(R.string.field_user)) },
                    isError = showErrors && !userValid,
                    supportingText = { if (showErrors && !userValid) Text(stringResource(R.string.error_user)) },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth(),
                )

                val useKey = draft.keyPath.isNotEmpty()
                Text(stringResource(R.string.login_method), style = MaterialTheme.typography.labelLarge)
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    FilterChip(
                        selected = !useKey,
                        onClick = { if (useKey) draft = draft.copy(keyPath = "") },
                        label = { Text(stringResource(R.string.login_password)) },
                    )
                    FilterChip(
                        selected = useKey,
                        onClick = { if (!useKey) keyLauncher.launch(arrayOf("*/*")) },
                        label = { Text(stringResource(R.string.login_key)) },
                    )
                }
                if (!useKey) {
                    OutlinedTextField(
                        value = draft.password,
                        onValueChange = { draft = draft.copy(password = it) },
                        label = { Text(stringResource(R.string.field_password)) },
                        visualTransformation = PasswordVisualTransformation(),
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                } else {
                    TextButton(onClick = { keyLauncher.launch(arrayOf("*/*")) }, enabled = !importingKey) {
                        Text(stringResource(if (importingKey) R.string.importing else R.string.import_key))
                    }
                    Text(
                        text = stringResource(R.string.key_file_name, File(draft.keyPath).name),
                        style = MaterialTheme.typography.bodyMedium,
                    )
                }
                val pin = base.hostKeyPin
                if (pin.isNotEmpty() && !draft.clearPin) {
                    Text(
                        text = stringResource(R.string.pinned_host_key, pin),
                        style = MaterialTheme.typography.bodyMedium,
                    )
                    TextButton(onClick = { draft = draft.copy(clearPin = true) }) { Text(stringResource(R.string.clear_pin)) }
                }
                importError?.let { res ->
                    Text(stringResource(res), color = MaterialTheme.colorScheme.error)
                }

                GroupTitle(stringResource(R.string.group_connection), modifier = Modifier.fillMaxWidth())
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    FilterChip(
                        selected = draft.mode == "global",
                        onClick = { draft = draft.copy(mode = "global") },
                        label = { Text(stringResource(R.string.mode_all_traffic)) },
                    )
                    FilterChip(
                        selected = draft.mode == "pac",
                        onClick = { draft = draft.copy(mode = "pac") },
                        label = { Text(stringResource(R.string.mode_rules)) },
                    )
                }
                Text(
                    text = stringResource(if (draft.mode == "pac") R.string.mode_rules_desc else R.string.mode_all_traffic_desc),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                if (draft.mode == "pac") {
                    OutlinedTextField(
                        value = draft.pac,
                        onValueChange = { draft = draft.copy(pac = it) },
                        label = { Text(stringResource(R.string.pac_field)) },
                        placeholder = { Text(stringResource(R.string.pac_field_hint)) },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    TextButton(onClick = {
                        pacLauncher.launch(arrayOf("application/javascript", "text/plain", "*/*"))
                    }, enabled = !importingPac) {
                        Text(stringResource(if (importingPac) R.string.importing else R.string.import_pac))
                    }
                }
                TextButton(onClick = { showApps = true }) {
                    Text(stringResource(R.string.excluded_apps, draft.excludedApps.size))
                }

                GroupTitle(stringResource(R.string.group_advanced), modifier = Modifier.fillMaxWidth())
                StackSelector(selected = draft.stack, onSelect = { draft = draft.copy(stack = it) })
                SwitchRow(
                    label = stringResource(R.string.auto_install_server),
                    checked = draft.installServer,
                    onChange = { draft = draft.copy(installServer = it) },
                )
                SwitchRow(
                    label = stringResource(R.string.peer_sharing),
                    checked = draft.peerSharing,
                    onChange = { draft = draft.copy(peerSharing = it) },
                )
            }
        }
    }

    if (showApps) {
        ModalBottomSheet(onDismissRequest = { showApps = false }) {
            AppPicker(
                initiallySelected = draft.excludedApps.toSet(),
                onChange = { draft = draft.copy(excludedApps = it.toList()) },
            )
        }
    }
    if (showDiscard) {
        AlertDialog(
            onDismissRequest = { showDiscard = false },
            title = { Text(stringResource(R.string.unsaved_title)) },
            text = { Text(stringResource(R.string.unsaved_text)) },
            confirmButton = {
                TextButton(onClick = { showDiscard = false; onBack() }) { Text(stringResource(R.string.discard_changes)) }
            },
            dismissButton = {
                TextButton(onClick = { showDiscard = false }) { Text(stringResource(R.string.keep_editing)) }
            },
        )
    }
}

/** A row with a label on the left and a switch on the right. */
@Composable
private fun SwitchRow(label: String, checked: Boolean, onChange: (Boolean) -> Unit) {
    Row(modifier = Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
        Text(text = label, style = MaterialTheme.typography.bodyLarge, modifier = Modifier.weight(1f))
        Switch(checked = checked, onCheckedChange = onChange)
    }
}
```

- [ ] **Step 5: Check what can be checked here**

There is no check for Kotlin on this machine. Re-read the two screens for these points and mark them as not compiled:

- Every `R.string` key exists in Task 1's list.
- Every operation of the old profile page still exists: add, edit, delete with confirmation, select the current profile (the connect page's profile sheet does this now), import a key, import a PAC file, choose excluded apps, choose the IP version, clear the host key pin, and discarding imported files when leaving without saving.
- No `Profile` field is lost in `toProfile`: compare the field list with `Profile.kt`.

- [ ] **Step 6: Commit**

```bash
git add android/app/src/main/java/dev/sship/app/ui
git commit -m "feat(android): add the profiles page and the full-page profile editor"
```

#### Corrections made during implementation

The editor code above was corrected after its review; the committed file is the reference:

- The draft is created once from the profile the editor was opened with, keyed on the profile id, and is not rebuilt when the store rewrites the profile. After a process restart the stored profiles are loaded after the page is first shown, so the snapshot is taken again once the list has loaded, and the draft is then filled from the stored profile unless it was restored with typed input.
- The draft is saved across rotation and process death with a saver.
- Files imported during the editing session are tracked in sets: a replaced import is discarded at once, imports the saved profile no longer uses are discarded after saving, and all remaining ones are discarded when the user leaves without saving.
- A cancelled import rethrows its cancellation exception.
- An import error is cleared when the next import starts and shows the exception's own message when there is one.
- A missing profile shows `profile_not_found` instead of the save-failure message.

---

### Task 6: Logs page and settings page

**Files:**
- Create: `android/app/src/main/java/dev/sship/app/ui/logs/LogsScreen.kt`
- Create: `android/app/src/main/java/dev/sship/app/ui/settings/SettingsScreen.kt`
- Create: `android/app/src/main/java/dev/sship/app/ui/settings/AppUpdateSection.kt`

**Interfaces:**
- Consumes: `PageScaffold`, `SettingRow`, `GroupTitle` from Task 3; `AppLogs` and `AppUpdater` as they are today; `dev.sship.mobile.Mobile`.
- Produces (used by Task 7):
  - `@Composable fun LogsScreen()` in `dev.sship.app.ui.logs`
  - `@Composable fun SettingsScreen()` in `dev.sship.app.ui.settings`

Background the implementer needs:

- Logs are read by polling `Mobile.getLogs()` every two seconds while the page is started; the old page does this in `ui/LogsScreen.kt` (lines 48–63). Keep that polling.
- The level filter and the copy of the level to the engine (`Mobile.setLogLevel(index)`) are kept exactly as in the old page (lines 65–92), including the rule that a line without a recognised level is always shown.
- `AppLogs` functions are `internal` to the app module, so the settings page can call them. `AppLogs.logDirectory(context)` is the directory of saved log files; `AppLogs.logFileUris(context, paths)` and `AppLogs.shareLogFilesIntent(uris)` build one share intent for several files; `AppLogs.shareLogFiles(context)` shares all saved files.
- The old `ui/LogsScreen.kt` and the update section in `ui/ConnectScreen.kt` stay in the tree until Task 7.

- [ ] **Step 1: Write the logs page**

Create `android/app/src/main/java/dev/sship/app/ui/logs/LogsScreen.kt`:

```kotlin
package dev.sship.app.ui.logs

import android.content.Intent
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.input.nestedscroll.NestedScrollConnection
import androidx.compose.ui.input.nestedscroll.NestedScrollSource
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.compose.runtime.LaunchedEffect
import androidx.lifecycle.repeatOnLifecycle
import dev.sship.app.R
import dev.sship.app.ui.common.PageScaffold
import dev.sship.mobile.Mobile
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext

/** Level names as they appear in log lines. Their index is also the level number. */
private val levelNames = listOf("debug", "info", "warn", "error")

/** Keeps the lines of the chosen level and above; lines without a level are always kept. */
private fun filterLogs(raw: String, minLevel: Int): List<String> = raw.lines().filter { line ->
    val level = line.split(' ').getOrNull(1)?.lowercase()
    when (level) {
        "debug" -> 0 >= minLevel
        "info" -> 1 >= minLevel
        "warn", "warning" -> 2 >= minLevel
        "error" -> 3 >= minLevel
        else -> true
    }
}

/** The logs of the current level, with copy and share at the bottom. */
@Composable
fun LogsScreen() {
    val context = LocalContext.current
    val lifecycleOwner = LocalLifecycleOwner.current
    val clipboard = LocalClipboardManager.current
    val snackbarHostState = remember { SnackbarHostState() }
    var logs by remember { mutableStateOf("") }
    var minLevel by rememberSaveable { mutableIntStateOf(0) }
    var menuOpen by remember { mutableStateOf(false) }
    var followLatest by remember { mutableStateOf(true) }
    val listState = rememberLazyListState()

    LaunchedEffect(lifecycleOwner) {
        lifecycleOwner.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                logs = withContext(Dispatchers.IO) { Mobile.getLogs() }
                delay(2_000)
            }
        }
    }
    val lines = remember(logs, minLevel) { filterLogs(logs, minLevel) }

    // New lines appear at the bottom unless the user has scrolled up.
    val scrollConnection = remember {
        object : NestedScrollConnection {
            override fun onPreScroll(available: Offset, source: NestedScrollSource): Offset {
                if (available.y > 0) followLatest = false
                return Offset.Zero
            }

            override fun onPostScroll(consumed: Offset, available: Offset, source: NestedScrollSource): Offset {
                if (!listState.canScrollForward && available.y < 0) followLatest = true
                return Offset.Zero
            }
        }
    }
    LaunchedEffect(lines) {
        if (followLatest && lines.isNotEmpty()) listState.scrollToItem(lines.lastIndex)
    }

    PageScaffold(snackbarHostState = snackbarHostState) { padding ->
        Column(modifier = Modifier.fillMaxSize().padding(padding)) {
            Row(
                modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 4.dp),
                horizontalArrangement = Arrangement.End,
            ) {
                TextButton(onClick = { menuOpen = true }) {
                    Text(stringResource(R.string.log_level) + ": " + levelNames[minLevel])
                }
                DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                    levelNames.forEachIndexed { index, name ->
                        DropdownMenuItem(
                            text = { Text(name) },
                            onClick = {
                                minLevel = index
                                Mobile.setLogLevel(index)
                                menuOpen = false
                            },
                        )
                    }
                }
            }
            if (lines.isEmpty()) {
                Box(modifier = Modifier.weight(1f).fillMaxWidth(), contentAlignment = Alignment.Center) {
                    Text(
                        text = stringResource(R.string.log_empty),
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            } else {
                LazyColumn(
                    state = listState,
                    modifier = Modifier.weight(1f).fillMaxWidth().padding(horizontal = 16.dp),
                    nestedScroll = { scrollConnection },
                ) {
                    itemsIndexed(lines) { _, line ->
                        Text(
                            text = line,
                            style = MaterialTheme.typography.bodySmall,
                            fontFamily = FontFamily.Monospace,
                        )
                    }
                }
                if (!followLatest) {
                    TextButton(
                        onClick = { followLatest = true },
                        modifier = Modifier.align(Alignment.CenterHorizontally),
                    ) { Text(stringResource(R.string.jump_to_latest)) }
                }
            }
            Row(
                modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 8.dp),
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                TextButton(
                    onClick = { clipboard.setText(AnnotatedString(lines.joinToString("\n"))) },
                    modifier = Modifier.weight(1f),
                ) { Text(stringResource(R.string.copy)) }
                TextButton(
                    onClick = {
                        val send = Intent(Intent.ACTION_SEND).apply {
                            type = "text/plain"
                            putExtra(Intent.EXTRA_TEXT, lines.joinToString("\n"))
                        }
                        context.startActivity(Intent.createChooser(send, context.getString(R.string.share_logs_title)))
                    },
                    modifier = Modifier.weight(1f),
                ) { Text(stringResource(R.string.share)) }
            }
        }
    }
}
```

- [ ] **Step 2: Move the app update section**

Create `android/app/src/main/java/dev/sship/app/ui/settings/AppUpdateSection.kt`:

- Change the package line to `package dev.sship.app.ui.settings`.
- Copy the composable `AppUpdateSection` from the old `ui/ConnectScreen.kt` (lines 251–422) into it, together with the imports it needs. Keep its logic exactly: the same state variables, the same install and download steps, the same calls to `AppUpdater`, `ApkVerifier` and `Mobile`, and the same log lines written with `Mobile.addLog`.
- Replace each string literal with a resource, as in this table:

| Literal in the old code | Resource |
|---|---|
| `"Install permission granted. Tap Install update."` | `R.string.install_permission_granted` |
| `"Allow sship to install unknown apps in Android Settings, then tap Install update."` | `R.string.install_permission_required` (both places) |
| `"Update installed"` | `R.string.update_installed` |
| `"The update was not installed. The current app is unchanged."` | `R.string.update_not_installed` |
| `"Cannot start the system installer. The current app is unchanged."` | `R.string.installer_unavailable` |
| `"Downloading…"` | `R.string.downloading` |
| `"Checking…"` | `R.string.checking` |
| `"Update failed: …"` | `stringResource(R.string.update_failed, text)` |
| `"Update check failed: …"` | `stringResource(R.string.update_check_failed, text)` |
| `"You are up to date (…)."` | `stringResource(R.string.up_to_date, version)` |
| `"Install update"` | `R.string.install_update` |
| `"Check for app updates"` | `R.string.check_update` |
| `"Update available"` | `R.string.update_available_title` |
| the long dialog text with both versions | `stringResource(R.string.update_available_text, target, current)` |
| `"Download and install"` | `R.string.download_and_install` |
| `"Not now"` | `R.string.not_now` |

- Change the composable's declaration to `@Composable internal fun AppUpdateSection()` so the settings page can call it.
- The messages are kept in `rememberSaveable` state as `String` values. Because a saved message should not stay in one language after the system language changes, store a small sealed value instead: `UpdateMessage(textRes: Int, detail: String?)` for messages that come from a resource, and render it with `stringResource` when it is shown. The exception texts that are interpolated (`it.message ?: it.javaClass.simpleName`) stay strings in `detail`.

- [ ] **Step 3: Write the settings page**

Create `android/app/src/main/java/dev/sship/app/ui/settings/SettingsScreen.kt`:

```kotlin
package dev.sship.app.ui.settings

import android.content.ActivityNotFoundException
import android.content.Intent
import android.provider.Settings
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import dev.sship.app.AppLogs
import dev.sship.app.BuildConfig
import dev.sship.app.R
import dev.sship.app.ui.common.GroupTitle
import dev.sship.app.ui.common.PageScaffold
import dev.sship.app.ui.common.SettingRow
import dev.sship.mobile.Mobile
import java.io.File
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/** Settings of the app itself: updates, saved log files, always-on VPN and about. */
@Composable
fun SettingsScreen() {
    val context = LocalContext.current
    val snackbarHostState = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()
    var savedLogs by remember { mutableStateOf(emptyList<String>()) }
    var deleting by remember { mutableStateOf<String?>(null) }

    LaunchedEffect(Unit) {
        savedLogs = withContext(Dispatchers.IO) { Mobile.logFiles().split('\n').filter { it.isNotBlank() } }
    }

    PageScaffold(snackbarHostState = snackbarHostState) { padding ->
        Column(
            modifier = Modifier.fillMaxSize().padding(padding).verticalScroll(rememberScrollState()).padding(bottom = 24.dp),
        ) {
            AppUpdateSection()

            GroupTitle(stringResource(R.string.saved_logs))
            SettingRow(
                title = stringResource(R.string.saved_logs),
                supporting = if (savedLogs.isEmpty()) stringResource(R.string.saved_logs_empty)
                else stringResource(R.string.saved_logs_count, savedLogs.size),
                onClick = { AppLogs.shareLogFiles(context) },
            )
            savedLogs.forEach { path ->
                val file = File(path)
                SettingRow(
                    title = file.name,
                    onClick = { shareOne(context, path) },
                    trailing = {
                        TextButton(onClick = { deleting = path }) { Text(stringResource(R.string.delete)) }
                    },
                )
            }

            GroupTitle(stringResource(R.string.always_on_vpn))
            SettingRow(
                title = stringResource(R.string.always_on_vpn),
                supporting = stringResource(R.string.open_system_settings),
                onClick = {
                    try {
                        context.startActivity(Intent(Settings.ACTION_VPN_SETTINGS))
                    } catch (_: ActivityNotFoundException) {
                    }
                },
            )

            GroupTitle(stringResource(R.string.about))
            SettingRow(
                title = stringResource(R.string.version, BuildConfig.VERSION_NAME),
                onClick = {},
            )
            SettingRow(
                title = stringResource(R.string.project_homepage),
                onClick = {
                    try {
                        context.startActivity(Intent(Intent.ACTION_VIEW, android.net.Uri.parse("https://github.com/wencaiwulue/sship")))
                    } catch (_: ActivityNotFoundException) {
                    }
                },
            )
        }
    }

    deleting?.let { path ->
        AlertDialog(
            onDismissRequest = { deleting = null },
            title = { Text(stringResource(R.string.delete_log_title)) },
            text = { Text(stringResource(R.string.delete_log_text, File(path).name)) },
            confirmButton = {
                TextButton(onClick = {
                    deleteSavedLog(context, path)
                    savedLogs = savedLogs - path
                    deleting = null
                }) { Text(stringResource(R.string.delete)) }
            },
            dismissButton = {
                TextButton(onClick = { deleting = null }) { Text(stringResource(R.string.cancel)) }
            },
        )
    }
}

/** Shares one saved log file. */
private fun shareOne(context: android.content.Context, path: String) {
    val intent = AppLogs.shareLogFilesIntent(AppLogs.logFileUris(context, listOf(path)))
    context.startActivity(Intent.createChooser(intent, context.getString(R.string.share_logs_title)))
}

/** Deletes a saved log file, but only a file inside the log directory. */
private fun deleteSavedLog(context: android.content.Context, path: String) {
    val directory = AppLogs.logDirectory(context).canonicalFile
    val file = runCatching { File(path).canonicalFile }.getOrNull() ?: return
    if (file.path.startsWith(directory.path + File.separator)) file.delete()
}
```

Add `import android.content.Intent` if the compiler reports it missing after the file is moved from the editor, and remove imports that the compiler reports as unused.

- [ ] **Step 4: Check what can be checked here**

There is no check for Kotlin on this machine. Re-read the three files for these points and mark them as not compiled:

- Every `R.string` key exists in Task 1's list.
- The logs page still copies and shares the filtered logs, and still passes the chosen level to the engine.
- The settings page shows the update section with the old behaviour, the saved log files with share and delete, the always-on VPN setting and the about rows.
- The saved-log delete only removes a file inside the log directory.

- [ ] **Step 5: Commit**

```bash
git add android/app/src/main/java/dev/sship/app/ui
git commit -m "feat(android): add the logs page and the settings page"
```

---

### Task 7: Navigation with four pages

**Files:**
- Modify: `android/app/src/main/java/dev/sship/app/MainActivity.kt`
- Delete: `android/app/src/main/java/dev/sship/app/ui/ConnectScreen.kt`
- Delete: `android/app/src/main/java/dev/sship/app/ui/ProfilesScreen.kt`
- Delete: `android/app/src/main/java/dev/sship/app/ui/LogsScreen.kt`

**Interfaces:**
- Consumes: the pages from Tasks 4 to 6, `Routes`, `EditorMode` and `SshipTheme`.
- Produces: the app with four tabs and the editor as a page of its own.

Background the implementer needs:

- `MainActivity` today keeps the notification permission request in `onCreate` and calls `installLogFiles(applicationContext)` there, and `requestLogFlush()` in `onPause`. Keep all of that unchanged.
- The old three screen files are no longer referenced once this task is done. `ProfilesViewModel` and the old `ProfileEditor` live in the old `ProfilesScreen.kt`; nothing else in the app uses them, so they go with the file.
- The navigation bar is hidden while the editor is open.

- [ ] **Step 1: Use the theme**

In `MainActivity.onCreate`, replace `MaterialTheme { SshipApp() }` with `SshipTheme { SshipApp() }` and add `import dev.sship.app.ui.theme.SshipTheme`. Remove the `MaterialTheme` import if it is no longer used.

- [ ] **Step 2: Replace the tabs and the navigation**

Replace the `Tab` enum and the `SshipApp` composable with:

```kotlin
private enum class Tab(val route: String, val labelRes: Int, val icon: ImageVector) {
    Connect(Routes.CONNECT, R.string.nav_connect, Icons.Filled.PlayArrow),
    Profiles(Routes.PROFILES, R.string.nav_profiles, Icons.Filled.List),
    Logs(Routes.LOGS, R.string.nav_logs, Icons.Filled.Terminal),
    Settings(Routes.SETTINGS, R.string.nav_settings, Icons.Filled.Settings),
}

@Composable
fun SshipApp() {
    val navController = rememberNavController()
    val context = LocalContext.current
    LaunchedEffect(Unit) { ProfilesStore.load(context) }
    val backStack by navController.currentBackStackEntryAsState()
    val currentRoute = backStack?.destination?.route
    val editorOpen = currentRoute == Routes.PROFILE_EDITOR

    fun openTab(route: String) {
        navController.navigate(route) {
            popUpTo(Routes.CONNECT) { saveState = true }
            launchSingleTop = true
            restoreState = true
        }
    }

    Scaffold(
        topBar = {
            TopAppBar(title = { Text(stringResource(R.string.app_name)) })
        },
        bottomBar = {
            if (!editorOpen) {
                NavigationBar {
                    Tab.entries.forEach { tab ->
                        val label = stringResource(tab.labelRes)
                        NavigationBarItem(
                            selected = currentRoute == tab.route,
                            onClick = { openTab(tab.route) },
                            icon = { Icon(tab.icon, contentDescription = label) },
                            label = { Text(label) },
                        )
                    }
                }
            }
        },
    ) { padding ->
        NavHost(
            navController = navController,
            startDestination = Routes.CONNECT,
            modifier = Modifier.padding(padding),
        ) {
            composable(Routes.CONNECT) { ConnectScreen(openTab = ::openTab) }
            composable(Routes.PROFILES) {
                ProfilesScreen(openEditor = { mode, id -> navController.navigate(Routes.profileEditor(mode, id)) })
            }
            composable(
                Routes.PROFILE_EDITOR,
                arguments = listOf(
                    navArgument("mode") { type = NavType.StringType },
                    navArgument("id") { type = NavType.StringType },
                ),
            ) { entry ->
                val mode = if (entry.arguments?.getString("mode") == "new") EditorMode.NEW else EditorMode.EDIT
                ProfileEditorScreen(
                    mode = mode,
                    profileId = entry.arguments?.getString("id").orEmpty(),
                    onBack = { navController.popBackStack() },
                )
            }
            composable(Routes.LOGS) { LogsScreen() }
            composable(Routes.SETTINGS) { SettingsScreen() }
        }
    }
}
```

Add the imports this code needs:

```kotlin
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.getValue
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.navigation.NavType
import androidx.navigation.compose.currentBackStackEntryAsState
import androidx.navigation.navArgument
import dev.sship.app.ui.common.EditorMode
import dev.sship.app.ui.common.Routes
import dev.sship.app.ui.connect.ConnectScreen
import dev.sship.app.ui.logs.LogsScreen
import dev.sship.app.ui.profiles.ProfileEditorScreen
import dev.sship.app.ui.profiles.ProfilesScreen
import dev.sship.app.ui.settings.SettingsScreen
```

`TopAppBar` needs `@OptIn(ExperimentalMaterial3Api::class)` on `SshipApp`; add the annotation and `import androidx.compose.material3.ExperimentalMaterial3Api`. Remove imports that the compiler reports as unused after the old screens are gone (for example the icons of the old tabs that are no longer referenced).

- [ ] **Step 3: Remove the old screens**

```bash
git rm android/app/src/main/java/dev/sship/app/ui/ConnectScreen.kt android/app/src/main/java/dev/sship/app/ui/ProfilesScreen.kt android/app/src/main/java/dev/sship/app/ui/LogsScreen.kt
```

Then search for anything that still refers to them or to an old text literal:

```bash
grep -rn 'dev.sship.app.ui.ConnectScreen\|dev.sship.app.ui.ProfilesScreen\|dev.sship.app.ui.LogsScreen\|ProfilesViewModel\|AppUpdateSection' android/app/src/main/java
grep -rn '"Connect"\|"Disconnect"\|"Retry"\|"Add profile"\|"Share saved logs"\|"Check for app updates"' android/app/src/main/java
```

Expected: the first command finds only `AppUpdateSection` in `ui/settings/AppUpdateSection.kt` and `ui/settings/SettingsScreen.kt`; the second finds nothing.

- [ ] **Step 4: Check what can be checked here**

There is no check for Kotlin on this machine. Mark the result as not compiled. Confirm by reading that `MainActivity.kt` still requests the notification permission, still installs the log files and still flushes them on pause.

- [ ] **Step 5: Commit**

```bash
git add android/app/src/main/java
git commit -m "feat(android): navigate between the four pages"
```

---

### Task 8: Compile, test and check in CI; update the docs

**Files:**
- Modify: `README.md` or `README_zh.md` and any file under `docs/` that describes the Android screens (only where they name the old pages)

**Interfaces:**
- Consumes: everything from Tasks 1 to 7.
- Produces: a branch that compiles, passes its unit tests and passes lint in the Android workflow; documentation that matches the new pages.

- [ ] **Step 1: Stop and report**

The implementer may not push. Commit nothing further and report DONE with the list of commits and every check marked as not verified. The controller pushes the branch; the Android workflow then runs `make android` (build of the Go library and the app), `gradle testDebugUnitTest` and `gradle lint -q`.

- [ ] **Step 2: Find the documentation that names the old pages**

Run from the repository root:

```bash
grep -rn -i 'logs tab\|profiles tab\|connect tab\|three tabs\|三个页面\|日志页\|配置页\|连接页' README.md README_zh.md docs AGENTS.md 2>/dev/null
```

Expected: a list of lines or no output. For each line that describes the old three pages or places the update check on the connect page, rewrite the sentence for the four pages (connect, profiles, logs, settings; the update check is on the settings page; the interface follows the system language). Do not change anything else in those files. If the command prints nothing, there is nothing to change.

- [ ] **Step 3: Commit**

```bash
git add README.md README_zh.md docs AGENTS.md
git commit -m "docs: describe the four Android pages"
```

Skip this step when Step 2 found nothing to change.

---

## Final verification

The controller runs these after Task 8, on the pushed branch:

1. The Android workflow of the pull request: `make android`, `gradle testDebugUnitTest` and `gradle lint -q` must pass. A compile error is fixed in the file the workflow names, then the branch is pushed again.
2. The unit test count: `gradle testDebugUnitTest` must report the 41 existing tests plus the new ones (10 in `ConnectDisplayTest`, 3 in `StringResourcesTest`).
3. In the workflow log: no lint error. Lint warnings that existed before this branch are not part of this change.
4. On this machine, after the last change to the resource files: the Python check of Task 1 prints the same key count for both files and no missing or empty key.

The look of the pages on a phone is not verified by anything in this plan. The final report must say so and name what to check by hand: the four tabs, the connect page in each state, the profile editor's three groups, the logs page's level menu and auto-scroll, the settings page, and both languages.
