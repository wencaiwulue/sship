package dev.sship.app.ui.settings

import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.provider.Settings
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import dev.sship.app.BuildConfig
import dev.sship.app.R
import dev.sship.app.logDirectory
import dev.sship.app.logFileUris
import dev.sship.app.shareLogFiles
import dev.sship.app.shareLogFilesIntent
import dev.sship.app.ui.common.GroupTitle
import dev.sship.app.ui.common.PageScaffold
import dev.sship.app.ui.common.SettingRow
import dev.sship.mobile.Mobile
import java.io.File
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/** Settings of the app itself: updates, saved log files, always-on VPN and about. */
@Composable
fun SettingsScreen() {
    val context = LocalContext.current
    val snackbarHostState = remember { SnackbarHostState() }
    var savedLogs by remember { mutableStateOf(emptyList<String>()) }
    var deleting by remember { mutableStateOf<String?>(null) }

    // LogFiles stats the log directory, so it must not run on the UI thread.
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
                onClick = { shareLogFiles(context) },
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
private fun shareOne(context: Context, path: String) {
    val intent = shareLogFilesIntent(logFileUris(context, listOf(path)))
    context.startActivity(Intent.createChooser(intent, context.getString(R.string.share_logs_title)))
}

/** Deletes a saved log file, but only a file inside the log directory. */
private fun deleteSavedLog(context: Context, path: String) {
    val directory = logDirectory(context).canonicalFile
    val file = runCatching { File(path).canonicalFile }.getOrNull() ?: return
    if (file.path.startsWith(directory.path + File.separator)) file.delete()
}
