package dev.sship.app.ui.logs

import android.content.Intent
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.gestures.scrollBy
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
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.input.nestedscroll.NestedScrollSource
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.input.nestedscroll.NestedScrollConnection
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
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
    // Starts at "debug" as the previous logs page did.
    var minLevel by rememberSaveable { mutableIntStateOf(0) }
    var menuOpen by remember { mutableStateOf(false) }
    // Saved so that coming back to this page keeps following (or not following) the latest lines.
    var followLatest by rememberSaveable { mutableStateOf(true) }
    val listState = rememberLazyListState()

    LaunchedEffect(lifecycleOwner) {
        lifecycleOwner.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                // GetLogs is a package-level Go function; keep the JNI and
                // string-copy work off the UI dispatcher.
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
    // Following the latest lines means keeping the newest line last on screen. scrollToItem puts the
    // newest line at the top of the list; scrolling on by a large amount stops at the end of the
    // content, so the newest line ends up at the bottom.
    LaunchedEffect(lines, followLatest) {
        if (followLatest && lines.isNotEmpty()) {
            listState.scrollToItem(lines.lastIndex)
            listState.scrollBy(Float.MAX_VALUE)
        }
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
                                // Selection controls BOTH capture (via the Go-side
                                // logrus level) and display filtering, so picking
                                // info actually stops debug entries being emitted.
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
                    modifier = Modifier.weight(1f).fillMaxWidth().padding(horizontal = 16.dp).nestedScroll(scrollConnection),
                ) {
                    // Log lines are only appended at the end, so an existing line keeps its index;
                    // the index is a stable key.
                    itemsIndexed(lines, key = { index, _ -> index }) { _, line ->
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
