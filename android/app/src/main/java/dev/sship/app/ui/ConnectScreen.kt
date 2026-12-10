package dev.sship.app.ui

import android.app.Activity
import android.net.VpnService
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.PlayArrow
import androidx.compose.material.icons.filled.Stop
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Icon
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.TextButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import dev.sship.app.Profile
import dev.sship.app.ProfilesStore
import dev.sship.app.VPN_CONSENT_GUIDANCE
import dev.sship.app.VpnController
import dev.sship.app.AppUpdater
import dev.sship.app.ApkVerifier
import dev.sship.app.BuildConfig
import dev.sship.app.VpnState
import dev.sship.app.canRequestInstalls
import dev.sship.mobile.AppUpdate
import dev.sship.mobile.Mobile
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File
import org.json.JSONObject

@Composable
fun ConnectScreen() {
    val context = LocalContext.current
    val clipboard = LocalClipboardManager.current
    val state by VpnController.state.collectAsStateWithLifecycle()
    val profiles by ProfilesStore.profiles.collectAsStateWithLifecycle()
    val currentId by ProfilesStore.currentId.collectAsStateWithLifecycle()
    // ProfilesStore.load owns any first-profile fallback. Do not conceal a
    // missing selection with a second, potentially disagreeing policy here.
    val current = profiles.firstOrNull { it.id == currentId }
    // Activity-result delivery can outlive this composition. Persist the exact
    // requested profile so RESULT_OK still connects after activity recreation.
    var pendingProfileJson by rememberSaveable { mutableStateOf<String?>(null) }
    val pendingProfile = pendingProfileJson?.let { json ->
        runCatching { Profile.fromJson(JSONObject(json)) }.getOrNull()
    }

    val consentLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.StartActivityForResult(),
    ) { result ->
        val approved = pendingProfile
        pendingProfileJson = null
        if (result.resultCode == Activity.RESULT_OK && approved != null) {
            VpnController.connect(context, approved)
        } else {
            Mobile.addLog("app: VPN consent denied")
            VpnController.update(VpnState.Failed(VPN_CONSENT_GUIDANCE))
        }
    }

    fun connectWithConsent(profile: Profile) {
        val consentIntent = VpnService.prepare(context)
        if (consentIntent == null) {
            // Consent was granted previously.
            VpnController.connect(context, profile)
        } else {
            // Keep the exact requested profile until Android returns a result.
            pendingProfileJson = profile.toJson().toString()
            consentLauncher.launch(consentIntent)
        }
    }

    Column(
        modifier = Modifier.fillMaxSize().padding(24.dp),
        verticalArrangement = Arrangement.Center,
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        val headline = when (val currentState = state) {
            is VpnState.Connected -> "${currentState.profileName} · connected"
            is VpnState.Connecting -> "Connecting ${currentState.profileName}…"
            is VpnState.Preparing -> "Preparing ${currentState.profileName}…"
            is VpnState.Reconnecting ->
                "Reconnecting ${currentState.profileName} (attempt ${currentState.attempt})…"
            is VpnState.Failed -> "Failed: ${currentState.reason}"
            VpnState.Disconnected -> "Disconnected"
        }
        Text(headline, fontSize = 18.sp)

        val connected = state as? VpnState.Connected
        var now by remember { mutableStateOf(System.currentTimeMillis()) }
        LaunchedEffect(connected) {
            if (connected != null) {
                while (true) {
                    now = System.currentTimeMillis()
                    delay(30_000)
                }
            }
        }
        connected?.let {
            val minutes = (now - it.since).coerceAtLeast(0) / 60_000
            Text("$minutes min", fontSize = 14.sp)
            // Advisory: shown for the whole session, independent of peer state.
            it.compatibilityWarning?.let { warning ->
                Spacer(Modifier.height(8.dp))
                Text(
                    warning,
                    color = MaterialTheme.colorScheme.error,
                    style = MaterialTheme.typography.bodyMedium,
                )
            }
            it.connectivityWarning?.let { warning ->
                Spacer(Modifier.height(8.dp))
                Text(
                    warning,
                    color = MaterialTheme.colorScheme.error,
                    style = MaterialTheme.typography.bodyMedium,
                )
            }
            it.peerAddress?.let { address ->
                Spacer(Modifier.height(8.dp))
                Text("Local peer address: $address", style = MaterialTheme.typography.bodyMedium)
            }
            it.peerError?.let { error ->
                Spacer(Modifier.height(8.dp))
                Text(
                    "Peer sharing error: $error",
                    color = MaterialTheme.colorScheme.error,
                    style = MaterialTheme.typography.bodyMedium,
                )
            }
            // Reset is offered for a working lease (release/rotate the address)
            // or an allocation error the server can resolve — not for an
            // unexplained registration failure, which a reset would not fix.
            if (it.peerAddress != null || it.peerErrorResettable) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    it.peerAddress?.let { address ->
                        TextButton(onClick = { clipboard.setText(AnnotatedString(address)) }) {
                            Text("Copy")
                        }
                    }
                    OutlinedButton(onClick = { VpnController.resetPeerLease(context) }) {
                        Text("Reset peer address")
                    }
                }
            }
        }

        current?.let {
            Spacer(Modifier.height(12.dp))
            Text(
                "Profile: ${it.displayName}",
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                style = MaterialTheme.typography.bodyMedium,
            )
        } ?: run {
            Spacer(Modifier.height(12.dp))
            Text(
                "Add a profile to connect.",
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                style = MaterialTheme.typography.bodyMedium,
            )
        }

        Spacer(Modifier.height(24.dp))
        when (state) {
            is VpnState.Connected,
            is VpnState.Connecting,
            is VpnState.Preparing,
            is VpnState.Reconnecting -> {
                Button(onClick = { VpnController.disconnect(context) }) {
                    Icon(
                        imageVector = Icons.Filled.Stop,
                        contentDescription = "Disconnect",
                        modifier = Modifier.size(18.dp),
                    )
                    Spacer(Modifier.width(8.dp))
                    Text("Disconnect")
                }
            }
            VpnState.Disconnected,
            is VpnState.Failed -> {
                // The activity is foreground for button callbacks, so Android 12+
                // permits VpnController's startService call after consent.
                Button(
                    enabled = current != null && pendingProfile == null,
                    onClick = { current?.let(::connectWithConsent) },
                ) {
                    Icon(
                        imageVector = Icons.Filled.PlayArrow,
                        contentDescription = "Connect",
                        modifier = Modifier.size(18.dp),
                    )
                    Spacer(Modifier.width(8.dp))
                    Text("Connect")
                }
            }
        }

        if (state is VpnState.Failed) {
            Spacer(Modifier.height(16.dp))
            OutlinedButton(
                enabled = current != null && pendingProfile == null,
                onClick = { current?.let(::connectWithConsent) },
            ) {
                Text("Retry")
            }
        }

        Spacer(Modifier.height(24.dp))
        AppUpdateSection()
    }
}

/**
 * Manual app update: the only place that asks for the latest release. Nothing
 * runs at startup, and only the app is updated — never the remote server.
 * The APK is downloaded into the private cache, checked against the release
 * checksum and the installed app's signing certificate, then handed to the
 * system installer, which asks for the user's consent.
 */
@Composable
private fun AppUpdateSection() {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    var busy by remember { mutableStateOf(false) }
    var busyLabel by remember { mutableStateOf("") }
    var message by rememberSaveable { mutableStateOf<String?>(null) }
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
                    "Install permission granted. Tap Install update."
                } else {
                    "Allow sship to install unknown apps in Android Settings, then tap Install update."
                }
        } else {
            readyPath = null
            if (result.resultCode == Activity.RESULT_OK) {
                Mobile.addLog("app: update installed")
                message = "Update installed"
            } else {
                Mobile.addLog("app: update cancelled or failed in the system installer")
                message = "The update was not installed. The current app is unchanged."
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
                message = "Allow sship to install unknown apps in Android Settings, then tap Install update."
            }
            AppUpdater.InstallResult.Started -> message = null
            is AppUpdater.InstallResult.Unavailable -> {
                pendingInstallPath = null
                readyPath = null
                updater.discard(path)
                message = "Cannot start the system installer. The current app is unchanged."
            }
        }
    }

    fun download(update: AppUpdate) {
        release = null
        busy = true
        busyLabel = "Downloading…"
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
                message = "Update failed: ${it.message ?: it.javaClass.simpleName}"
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
        busyLabel = "Checking…"
        message = null
        scope.launch {
            val result = runCatching {
                withContext(Dispatchers.IO) { Mobile.checkAppUpdate(BuildConfig.VERSION_NAME) }
            }
            busy = false
            val update = result.getOrElse {
                if (it is CancellationException) throw it
                Mobile.addLog("app: update check failed: ${it.message}")
                message = "Update check failed: ${it.message ?: it.javaClass.simpleName}"
                return@launch
            }
            if (update.getUpdateAvailable()) {
                release = update
            } else {
                message = "You are up to date (${update.getCurrentVersion()})."
            }
        }
    }

    Column(horizontalAlignment = Alignment.CenterHorizontally) {
        message?.let {
            Text(
                it,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                style = MaterialTheme.typography.bodyMedium,
            )
        }
        if (readyPath != null) {
            Spacer(Modifier.height(8.dp))
            OutlinedButton(enabled = !busy, onClick = { readyPath?.let(::install) }) {
                Text("Install update")
            }
        }
        Spacer(Modifier.height(8.dp))
        OutlinedButton(enabled = !busy, onClick = ::check) {
            Text(if (busy) busyLabel else "Check for app updates")
        }
    }

    release?.let { update ->
        AlertDialog(
            onDismissRequest = { release = null },
            title = { Text("Update available") },
            text = {
                Text(
                    "sship ${update.getTargetVersion()} is available (installed ${update.getCurrentVersion()}).\n\n" +
                        "Installing the update interrupts the VPN connection.",
                )
            },
            confirmButton = {
                TextButton(onClick = { download(update) }) { Text("Download and install") }
            },
            dismissButton = {
                TextButton(onClick = { release = null }) { Text("Not now") }
            },
        )
    }
}
