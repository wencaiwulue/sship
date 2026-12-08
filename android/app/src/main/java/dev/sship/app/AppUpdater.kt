package dev.sship.app

import android.content.ActivityNotFoundException
import android.content.ClipData
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.provider.Settings
import android.util.Log
import androidx.core.content.FileProvider
import java.io.File

/**
 * Hands a verified update APK to the Android system installer. It never
 * installs anything itself: the user consents in the system UI, and a
 * cancelled or failed install leaves the current app as it is. The VPN state
 * is deliberately not touched here; the UI warns that installing interrupts
 * the VPN.
 */
class AppUpdater(
    private val context: Context,
    // Injectable so tests can model the unknown-sources consent state.
    private val canInstall: () -> Boolean = { canRequestInstalls(context) },
    // Starts the installer intent and the unknown-sources settings intent.
    // The Compose UI passes an activity-result launcher so a cancelled
    // install and the return from Settings are reported back; tests capture it.
    private val launch: (Intent) -> Unit = { context.startActivity(it) },
) {
    sealed interface InstallResult {
        /** Android has not been allowed to install from this source; the system consent screen is open. */
        data object PermissionRequired : InstallResult

        /** The system installer is showing the APK; the user decides. */
        data object Started : InstallResult

        /** The device offered no installer. Nothing was installed. */
        data class Unavailable(val reason: String) : InstallResult
    }

    /**
     * Opens the system installer for the APK at [path], after [ApkVerifier]
     * accepted it. On Android 8+ the app must first be allowed to install
     * unknown apps: without that consent, the Android settings screen for this
     * package is opened and [InstallResult.PermissionRequired] is returned.
     * Nothing is installed in that case; the caller offers the same file
     * again once the user returns.
     */
    fun install(path: String): InstallResult {
        if (!canInstall()) {
            requestInstallPermission()
            return InstallResult.PermissionRequired
        }
        val intent = try {
            installerIntent(File(path))
        } catch (e: Exception) {
            Log.w(TAG, "cannot open the system installer", e)
            return InstallResult.Unavailable(e.message ?: e.javaClass.simpleName)
        }
        try {
            launch(intent)
        } catch (e: ActivityNotFoundException) {
            Log.w(TAG, "no system package installer", e)
            return InstallResult.Unavailable("No system package installer is available")
        } catch (e: SecurityException) {
            Log.w(TAG, "system package installer rejected the request", e)
            return InstallResult.Unavailable(e.message ?: e.javaClass.simpleName)
        }
        return InstallResult.Started
    }

    /**
     * Removes a downloaded APK. Called when the install was cancelled or
     * failed, or before a new download replaces it.
     */
    fun discard(path: String) {
        val file = File(path)
        if (file.exists() && !file.delete()) {
            Log.w(TAG, "could not remove the downloaded update ${file.name}")
        }
    }

    private fun requestInstallPermission() {
        val intent = Intent(
            Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
            Uri.parse("package:${context.packageName}"),
        )
        // Through the same callback as the installer intent, so the caller
        // observes the user's return from Android Settings. No installer
        // intent is sent: the permission is still missing.
        try {
            launch(intent)
        } catch (e: ActivityNotFoundException) {
            Log.w(TAG, "no unknown-sources settings screen", e)
        } catch (e: SecurityException) {
            Log.w(TAG, "the settings screen rejected the request", e)
        }
    }

    // Only updates/ inside the app's private cache is reachable through the
    // provider (res/xml/update_paths.xml); nothing else is shared.
    private fun installerIntent(apk: File): Intent {
        val uri = FileProvider.getUriForFile(context, "${context.packageName}.updates", apk)
        return Intent(Intent.ACTION_VIEW)
            .setDataAndType(uri, "application/vnd.android.package-archive")
            .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
            .apply { clipData = ClipData.newRawUri(APK_CLIPS, uri) }
    }

    private companion object {
        const val TAG = "sship-update"
        const val APK_CLIPS = "sship update"
    }
}

/** True when this app may ask the system to install an APK. */
internal fun canRequestInstalls(context: Context): Boolean =
    Build.VERSION.SDK_INT < Build.VERSION_CODES.O || context.packageManager.canRequestPackageInstalls()
