package dev.sship.app.ui.settings

import android.app.Activity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.listSaver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import dev.sship.app.ApkVerifier
import dev.sship.app.AppUpdater
import dev.sship.app.BuildConfig
import dev.sship.app.R
import dev.sship.app.canRequestInstalls
import dev.sship.app.ui.common.SettingRow
import dev.sship.mobile.AppUpdate
import dev.sship.mobile.DownloadProgressListener
import dev.sship.mobile.Mobile
import java.io.File
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * A message of the update section: the text comes from a resource, so a saved
 * message follows the system language after it changes. [detail] is the text
 * interpolated into the resource, when the message explains a failure.
 */
private data class UpdateMessage(val textRes: Int, val detail: String?)

/** One progress report of the update download. */
internal data class UpdateDownloadProgress(val downloaded: Long, val total: Long)

/** Saves an [UpdateMessage] as its resource and detail, so it survives activity recreation. */
private val UpdateMessageSaver = listSaver<UpdateMessage?, Any>(
    save = { message -> message?.let { listOf(it.textRes, it.detail ?: "") } ?: emptyList() },
    restore = { saved ->
        if (saved.isEmpty()) null else UpdateMessage(saved[0] as Int, saved[1] as String)
    },
)

/**
 * Manual app update: the only place that asks for the latest release. Nothing
 * runs at startup, and only the app is updated — never the remote server.
 * The APK is downloaded into the private cache, checked against the release
 * checksum and the installed app's signing certificate, then handed to the
 * system installer, which asks for the user's consent.
 */
@Composable
internal fun AppUpdateSection() {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    var busy by remember { mutableStateOf(false) }
    var busyLabelRes by remember { mutableIntStateOf(R.string.checking) }
    var message by rememberSaveable(stateSaver = UpdateMessageSaver) { mutableStateOf<UpdateMessage?>(null) }
    // A verified download waiting for the installer or the unknown-sources
    // consent; a plain path so it survives activity recreation.
    var readyPath by rememberSaveable { mutableStateOf<String?>(null) }
    // The installer is a separate activity and its result can outlive this
    // composition, so the path of the APK being installed is saved as well.
    var pendingInstallPath by rememberSaveable { mutableStateOf<String?>(null) }
    // True while the unknown-sources settings screen opened for this APK is
    // in front: its result is a return from Settings, not an install attempt.
    var awaitingInstallConsent by rememberSaveable { mutableStateOf(false) }
    var release by remember { mutableStateOf<AppUpdate?>(null) }
    // The update last offered to the row's button, kept so a failed download can be retried.
    var offeredUpdate by remember { mutableStateOf<AppUpdate?>(null) }
    var downloadProgress by remember { mutableStateOf<UpdateDownloadProgress?>(null) }
    // The Go side calls this on its own goroutine; the row is changed on the main thread.
    val downloadListener = remember {
        object : DownloadProgressListener {
            override fun onDownloadProgress(downloaded: Long, total: Long) {
                scope.launch {
                    downloadProgress = UpdateDownloadProgress(downloaded, total)
                }
            }
        }
    }

    val installLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.StartActivityForResult(),
    ) { result ->
        val path = pendingInstallPath
        pendingInstallPath = null
        if (awaitingInstallConsent) {
            // Back from Android Settings. Nothing was installed, so the
            // verified download is kept for the "Install update" button.
            awaitingInstallConsent = false
            Mobile.addLog("app: returned from the install permission settings")
            message =
                if (canRequestInstalls(context)) {
                    UpdateMessage(R.string.install_permission_granted, null)
                } else {
                    UpdateMessage(R.string.install_permission_required, null)
                }
        } else {
            readyPath = null
            if (result.resultCode == Activity.RESULT_OK) {
                Mobile.addLog("app: update installed")
                message = UpdateMessage(R.string.update_installed, null)
            } else {
                Mobile.addLog("app: update cancelled or failed in the system installer")
                message = UpdateMessage(R.string.update_not_installed, null)
            }
            path?.let { AppUpdater(context).discard(it) }
        }
    }
    val updater = remember(context) { AppUpdater(context, launch = { installLauncher.launch(it) }) }
    // Null only if the installed app's own signature cannot be read; every
    // download then fails verification instead of crashing this screen.
    val verifier = remember(context) {
        runCatching { ApkVerifier.forInstalledApp(context) }.getOrNull()
    }

    fun install(path: String) {
        pendingInstallPath = path
        // Only a settings screen opened by this call may report a consent return.
        awaitingInstallConsent = false
        when (updater.install(path)) {
            AppUpdater.InstallResult.PermissionRequired -> {
                // Nothing was installed: Android asked the user to allow this
                // app as an install source. The download is kept for the next tap.
                pendingInstallPath = null
                awaitingInstallConsent = true
                Mobile.addLog("app: install permission required")
                message = UpdateMessage(R.string.install_permission_required, null)
            }
            AppUpdater.InstallResult.Started -> message = null
            is AppUpdater.InstallResult.Unavailable -> {
                pendingInstallPath = null
                readyPath = null
                updater.discard(path)
                message = UpdateMessage(R.string.installer_unavailable, null)
            }
        }
    }

    fun download(update: AppUpdate) {
        release = null
        busy = true
        busyLabelRes = R.string.downloading
        message = null
        downloadProgress = null
        scope.launch {
            val result = runCatching {
                val path = withContext(Dispatchers.IO) {
                    Mobile.downloadAppUpdateWithProgress(update, context.cacheDir.absolutePath, downloadListener)
                }
                try {
                    val pinned = checkNotNull(verifier) { "Cannot read the installed app signature" }
                    withContext(Dispatchers.IO) { pinned.verify(File(path), update.getAPKSHA256()) }
                } catch (e: Exception) {
                    // A rejected file is never offered to the installer.
                    updater.discard(path)
                    throw e
                }
                path
            }
            busy = false
            downloadProgress = null
            val path = result.getOrElse {
                if (it is CancellationException) throw it
                Mobile.addLog("app: update download failed: ${it.message}")
                message = UpdateMessage(R.string.update_failed, it.message ?: it.javaClass.simpleName)
                return@launch
            }
            readyPath = path
            install(path)
        }
    }

    fun check() {
        readyPath?.let(updater::discard)
        readyPath = null
        busy = true
        busyLabelRes = R.string.checking
        message = null
        scope.launch {
            val result = runCatching {
                withContext(Dispatchers.IO) { Mobile.checkAppUpdate(BuildConfig.VERSION_NAME) }
            }
            busy = false
            val update = result.getOrElse {
                if (it is CancellationException) throw it
                Mobile.addLog("app: update check failed: ${it.message}")
                message = UpdateMessage(R.string.update_check_failed, it.message ?: it.javaClass.simpleName)
                return@launch
            }
            if (update.getUpdateAvailable()) {
                release = update
            } else {
                message = UpdateMessage(R.string.up_to_date, update.getCurrentVersion())
            }
        }
    }

    // The row's second line is the update state; the texts for "up to date"
    // and "update available" name the installed version themselves, so the
    // version is shown alone only while nothing has been reported yet.
    // While the update downloads, the second line is the download progress
    // and the bar under the row shows it as well; the button stays disabled.
    val available = release
    val reported = message
    val supporting = downloadProgress?.let { downloadProgressText(context, it.downloaded, it.total) } ?: when {
        available != null ->
            stringResource(R.string.update_available_text, available.getTargetVersion(), available.getCurrentVersion())
        reported != null ->
            reported.detail?.let { stringResource(reported.textRes, it) } ?: stringResource(reported.textRes)
        else -> stringResource(R.string.version, BuildConfig.VERSION_NAME)
    }
    // Retry repeats the step that failed: a check, or the download of the
    // update that was last offered. After a failed download that is no longer
    // remembered (the row was recreated), the button checks again instead.
    val failedCheck = reported?.textRes == R.string.update_check_failed
    val failedDownload = offeredUpdate.takeIf { reported?.textRes == R.string.update_failed }
    // Nothing checked yet and a failed check both run a check.
    val action: () -> Unit = when {
        busy -> ({})
        readyPath != null -> ({ readyPath?.let(::install) })
        available != null -> ({
            offeredUpdate = available
            download(available)
        })
        failedDownload != null -> ({ download(failedDownload) })
        else -> ({ offeredUpdate = null; check() })
    }
    SettingRow(
        title = stringResource(R.string.app_update),
        supporting = supporting,
        onClick = action,
        trailing = {
            TextButton(enabled = !busy, onClick = action) {
                Text(
                    stringResource(
                        when {
                            busy -> busyLabelRes
                            readyPath != null -> R.string.install_update
                            available != null -> R.string.download_and_install
                            failedDownload != null -> R.string.retry
                            failedCheck -> R.string.retry
                            else -> R.string.check_update
                        },
                    ),
                )
            }
        },
    )
    downloadProgress?.let { progress ->
        if (progress.total > 0) {
            LinearProgressIndicator(
                progress = { (progress.downloaded.toFloat() / progress.total).coerceIn(0f, 1f) },
                modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp),
            )
        } else {
            LinearProgressIndicator(modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp))
        }
    }
}
