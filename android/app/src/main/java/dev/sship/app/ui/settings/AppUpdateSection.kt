package dev.sship.app.ui.settings

import android.app.Activity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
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
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import dev.sship.app.ApkVerifier
import dev.sship.app.AppUpdater
import dev.sship.app.BuildConfig
import dev.sship.app.R
import dev.sship.app.canRequestInstalls
import dev.sship.mobile.AppUpdate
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
        scope.launch {
            val result = runCatching {
                val path = withContext(Dispatchers.IO) {
                    Mobile.downloadAppUpdate(update, context.cacheDir.absolutePath)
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

    // The page's column has no horizontal padding of its own; the rows around
    // this section are 16dp wide, so centre the buttons over the full width.
    Column(modifier = Modifier.fillMaxWidth(), horizontalAlignment = Alignment.CenterHorizontally) {
        message?.let { saved ->
            Text(
                text = saved.detail?.let { stringResource(saved.textRes, it) } ?: stringResource(saved.textRes),
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                style = MaterialTheme.typography.bodyMedium,
            )
        }
        if (readyPath != null) {
            Spacer(Modifier.height(8.dp))
            OutlinedButton(enabled = !busy, onClick = { readyPath?.let(::install) }) {
                Text(stringResource(R.string.install_update))
            }
        }
        Spacer(Modifier.height(8.dp))
        OutlinedButton(enabled = !busy, onClick = ::check) {
            Text(stringResource(if (busy) busyLabelRes else R.string.check_update))
        }
    }

    release?.let { update ->
        AlertDialog(
            onDismissRequest = { release = null },
            title = { Text(stringResource(R.string.update_available_title)) },
            text = {
                Text(
                    stringResource(
                        R.string.update_available_text,
                        update.getTargetVersion(),
                        update.getCurrentVersion(),
                    ),
                )
            },
            confirmButton = {
                TextButton(onClick = { download(update) }) { Text(stringResource(R.string.download_and_install)) }
            },
            dismissButton = {
                TextButton(onClick = { release = null }) { Text(stringResource(R.string.not_now)) }
            },
        )
    }
}
