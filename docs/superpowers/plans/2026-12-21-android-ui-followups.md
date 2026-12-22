# Android Interface Follow-ups Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Close three gaps the final review of the four-page interface left: the logs page's newest line, the profile editor's state across a screen rotation, and the app update row the design asks for.

**Architecture:** Each task changes one screen and its text resources only. The connecting, profile storage, update and log code stays as it is.

**Tech Stack:** Kotlin, Jetpack Compose (Material 3), Android resources, Android `ViewModel`, Gradle, GitHub Actions.

**Design:** `docs/superpowers/specs/2026-12-19-android-ui-redesign.md`.

## Global Constraints

- `VpnController.kt`、`ProfilesStore.kt`、`SshipVpnService.kt`、`AppUpdater.kt`、`ApkVerifier.kt`、`AppLogs.kt`、`Profile.kt` 和 Go 代码不做修改。
- 不新增功能；本计划只让三个页面符合已批准的设计或补上丢失的状态。
- 界面文字只放在 `values/strings.xml` 和 `values-zh/strings.xml`，两套的键必须一一对应。
- 本机没有 Android 开发环境：Kotlin 代码无法在本机编译。编译、单元测试和静态检查由 Android 工作流在 CI 上完成；本机无法执行的检查必须标记为未验证。
- 子代理不得推送、合并或创建发布。

## How to read this plan

The tasks state the behaviour each change must produce, the files to change and the names to use. They do not contain the Kotlin code: it cannot be compiled on the machine where the plan was written, and during the redesign the plan's own code was wrong in about a dozen places. The implementer writes the code against the project's existing code, the reviewer reads it against this plan, and CI is the compile gate.

---

### Task 1: Logs page shows the newest line at the bottom

**Files:**
- Modify: `android/app/src/main/java/dev/sship/app/ui/logs/LogsScreen.kt`

**Behaviour:**
- When the page follows the latest lines, the newest line is the last visible line at the bottom of the list, not the first line at the top.
- New lines keep appearing at the bottom while the user is at the end of the list. When the user scrolls up towards older lines, the page stops following; the button "jump to latest" (`R.string.jump_to_latest`) appears, and tapping it returns to the newest line at the bottom and resumes following.
- The level menu, the copy and share buttons and the level that is passed to the engine stay as they are.
- Whether the page follows the latest lines is kept when the user switches to another page and comes back, as the design asks for the scroll position.

**Interfaces:**
- Consumes: nothing from other tasks.
- Produces: `LogsScreen()` with the same signature.

**Steps:**
- [ ] Change the list so that the newest line is placed at the bottom when the page follows the latest lines. One way is a list laid out from the bottom (`reverseLayout`) with the newest line first; another is a scroll position that ends flush with the bottom. Choose one and say in the report which and why.
- [ ] Keep the follow state across page switches with `rememberSaveable`.
- [ ] Check by reading: every name and resource key used exists; no screen text is a literal; the file has no unused import.
- [ ] Commit: `fix(android): show the newest log line at the bottom`.

---

### Task 2: Profile editor keeps its state across rotation and shows why a save failed

**Files:**
- Create: `android/app/src/main/java/dev/sship/app/ui/profiles/ProfileEditorViewModel.kt`
- Modify: `android/app/src/main/java/dev/sship/app/ui/profiles/ProfileEditorScreen.kt`
- Modify: `android/app/src/main/res/values/strings.xml`, `android/app/src/main/res/values-zh/strings.xml`

**Behaviour:**
- A save that is in progress keeps its state when the screen rotates: the Save button stays disabled and shows "Saving…" until the store has answered.
- A save that fails shows a message that stays visible after a rotation. The message is the store's own reason when it has one (for example the text of `InvalidProfileException`), and the resource `could_not_save_profile` otherwise. Technical text is shown as it is.
- While a save is in progress, the editor does not treat leaving as "discard changes", and the files imported in the session are not discarded before the save has completed; this is the protection the editor has today, and it must also hold after a rotation.
- Everything else in the editor stays as it is: the draft, the imported files, the three groups, the unsaved-changes dialog.

**Interfaces:**
- Consumes: nothing from other tasks.
- Produces: a `ViewModel` in `dev.sship.app.ui.profiles` that owns the save state and the failure message of one editor; `ProfileEditorScreen(mode, profileId, onBack)` keeps its signature.

**Steps:**
- [ ] Add one string key to both files for the reason of a failed save: `save_failed_reason` with the text `%1$s` in both languages (the reason itself is not translated), placed after `could_not_save_profile`.
- [ ] Move the in-progress state and the failure message of a save into a `ViewModel` scoped to the editor's navigation entry, so that they outlive the composition. Look at how the project's old profile screen kept save state in a `ViewModel` (`git show 07db784:android/app/src/main/java/dev/sship/app/ui/ProfilesScreen.kt`) for the idea; do not restore that file.
- [ ] Show the failure message with the page's snackbar after a rotation as well.
- [ ] Check by reading: names and keys exist; both string files have the same keys; the old behaviour that must not change is untouched.
- [ ] Commit: `fix(android): keep the profile editor's save state across rotation`.

---

### Task 3: Settings page shows the app update as the design describes

**Files:**
- Modify: `android/app/src/main/java/dev/sship/app/ui/settings/AppUpdateSection.kt`
- Modify: `android/app/src/main/java/dev/sship/app/ui/settings/SettingsScreen.kt`
- Modify: `android/app/src/main/res/values/strings.xml`, `android/app/src/main/res/values-zh/strings.xml`

**Behaviour (from the design's settings page section):**
- The first entry of the settings page is the app update row. It shows the current version and the update state.
- The row has one button. Its label and action by state:
  - nothing checked yet, or no update: **Check for updates** (`R.string.check_update`).
  - an update is available: **Download and install** (`R.string.download_and_install`); the row's second line says that version X is available, with the installed version.
  - checking: **Checking…** (`R.string.checking`), disabled.
  - downloading: **Downloading…** (`R.string.downloading`), disabled.
  - the download is ready: **Install update** (`R.string.install_update`).
- When a check or a download fails, the row shows the failure and the button becomes **Retry** (`R.string.retry`).
- The dialog "Update available" with "Download and install" and "Not now" is no longer shown: the same two actions are the row's button and simply not tapping it. The text `update_available_text` (which says that installing interrupts the VPN connection) is shown as the row's second line while an update is available, so the warning is not lost.
- The permission flow for installing apps, the signature check of the downloaded file, the messages after the installer returns, and every call to `AppUpdater`, `ApkVerifier` and `Mobile` stay as they are.

**Interfaces:**
- Consumes: nothing from other tasks.
- Produces: `AppUpdateSection()` with the same signature; `SettingsScreen()` unchanged in signature.

**Steps:**
- [ ] Replace the dialog with the row's button and second line as described.
- [ ] Remove string keys that no screen uses after the change from both files (for example `update_available_title` if the dialog text is no longer shown); the parity test requires both files to stay in step.
- [ ] Check by reading: names and keys exist; both string files have the same keys; the update logic's calls are the same as before the change.
- [ ] Commit: `feat(android): show the app update as a row on the settings page`.

---

## Final verification

The controller pushes the branch after Task 3 and opens a pull request:

1. The Android workflow: the app builds, all unit tests pass, lint passes.
2. A whole-branch review reads the three changes against this plan.
3. On a phone (not possible in CI): the newest log line sits at the bottom; rotating the editor during a save keeps the button disabled; the update row on the settings page shows each state. The final report names these as not verified.
