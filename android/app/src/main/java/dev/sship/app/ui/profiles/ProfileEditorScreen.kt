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
