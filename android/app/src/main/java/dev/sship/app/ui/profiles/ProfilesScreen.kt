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
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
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
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.filterNotNull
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

    // A save that failed after the editor was left is reported here, where the
    // user is. The notice is taken before it is shown, so it is shown once.
    // The pending value is observed rather than used as the effect's key:
    // taking it would otherwise restart the effect and dismiss the message.
    LaunchedEffect(Unit) {
        snapshotFlow { EditorNotice.pending }
            .filterNotNull()
            .collectLatest { notice ->
                EditorNotice.take()
                snackbarHostState.showSnackbar(notice.text)
            }
    }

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
