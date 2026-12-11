package dev.sship.app.ui

import android.content.Intent
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Text
import androidx.compose.material3.FilterChip
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import dev.sship.app.shareLogFiles
import dev.sship.mobile.Mobile
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext

@Composable
fun LogsScreen() {
    val clipboard = LocalClipboardManager.current
    val context = LocalContext.current
    val lifecycleOwner = LocalLifecycleOwner.current
    var logs by remember { mutableStateOf("") }
    // The saved log files, read by the polling loop below. The "Share saved
    // logs" button only looks at this state: LogFiles stats the directory,
    // which must not happen on the UI thread at every recomposition.
    var savedLogFiles by remember { mutableStateOf<List<String>>(emptyList()) }

    LaunchedEffect(lifecycleOwner) {
        lifecycleOwner.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                // GetLogs and LogFiles are package-level Go functions; gobind
                // exposes them on the generated Mobile class using
                // lowerCamelCase. Keep the locking/JNI/string-copy and disk
                // work off the UI dispatcher.
                val (snapshot, savedPaths) = withContext(Dispatchers.IO) {
                    Mobile.getLogs() to Mobile.logFiles()
                }
                logs = snapshot
                savedLogFiles = savedPaths.split('\n').filter { it.isNotBlank() }
                delay(2_000)
            }
        }
    }

    val levelNames = listOf("debug", "info", "warn", "error")
    var minLevel by remember { mutableIntStateOf(0) }

    // Filter by level: keep lines at or above the selected level. App-authored
    // lines (no level token) are always shown. Copy/Share use the same filter.
    fun filterLogs(raw: String): String = raw.lineSequence().filter { line ->
        val level = line.split(' ').getOrNull(1)?.lowercase()
        val idx = levelNames.indexOf(if (level == "warning") "warn" else level)
        idx < 0 || idx >= minLevel
    }.joinToString("\n")

    Column(Modifier.fillMaxSize().padding(16.dp)) {
        Row {
            levelNames.forEachIndexed { i, name ->
                FilterChip(
                    selected = minLevel == i,
                    onClick = {
                        minLevel = i
                        // Selection controls BOTH capture (via the Go-side
                        // logrus level) and display filtering, so picking
                        // info actually stops debug entries being emitted.
                        dev.sship.mobile.Mobile.setLogLevel(i)
                    },
                    label = { Text(name) },
                    modifier = Modifier.padding(end = 4.dp),
                )
            }
        }
        Row {
            TextButton(onClick = { clipboard.setText(AnnotatedString(filterLogs(logs))) }) {
                Text("Copy")
            }
            TextButton(onClick = {
                val share = Intent(Intent.ACTION_SEND).apply {
                    type = "text/plain"
                    putExtra(Intent.EXTRA_TEXT, filterLogs(logs))
                }
                context.startActivity(Intent.createChooser(share, "Share sship logs"))
            }) {
                Text("Share")
            }
            TextButton(
                onClick = { shareLogFiles(context) },
                enabled = savedLogFiles.isNotEmpty(),
            ) {
                Text("Share saved logs")
            }
        }
        Text(
            filterLogs(logs),
            fontSize = 11.sp,
            fontFamily = FontFamily.Monospace,
            modifier = Modifier.weight(1f).verticalScroll(rememberScrollState()),
        )
    }
}
