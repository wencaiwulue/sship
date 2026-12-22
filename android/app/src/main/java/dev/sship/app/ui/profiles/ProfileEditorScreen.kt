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
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.listSaver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import dev.sship.app.Profile
import dev.sship.app.ProfilesStore
import dev.sship.app.R
import dev.sship.app.ui.common.EditorMode
import dev.sship.app.ui.common.GroupTitle
import dev.sship.app.ui.common.AppPicker
import dev.sship.app.ui.common.StackSelector
import java.io.File
import kotlinx.coroutines.CancellationException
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
        )
    }
}

/** Saves every field of [EditorDraft], so the input survives rotation and process death. */
private val EditorDraftSaver = listSaver<EditorDraft, Any>(
    save = { draft ->
        listOf(
            draft.name,
            draft.addr,
            draft.port,
            draft.user,
            draft.password,
            draft.keyPath,
            draft.clearPin,
            draft.mode,
            draft.pac,
            draft.stack,
            draft.installServer,
            draft.peerSharing,
            ArrayList(draft.excludedApps),
        )
    },
    restore = { saved ->
        EditorDraft(
            name = saved[0] as String,
            addr = saved[1] as String,
            port = saved[2] as String,
            user = saved[3] as String,
            password = saved[4] as String,
            keyPath = saved[5] as String,
            clearPin = saved[6] as Boolean,
            mode = saved[7] as String,
            pac = saved[8] as String,
            stack = saved[9] as String,
            installServer = saved[10] as Boolean,
            peerSharing = saved[11] as Boolean,
            excludedApps = (saved[12] as List<*>).map { it as String },
        )
    },
)

/** Saves a set of paths copied into private storage during this editing session. */
private val SessionPathsSaver = listSaver<Set<String>, Any>(
    save = { paths -> ArrayList(paths) },
    restore = { saved -> saved.map { it as String }.toSet() },
)

/**
 * An import failure: the text comes from a resource, so a saved error follows
 * the system language after it changes. [detail] is the exception's own
 * message, when it has one.
 */
private data class ImportError(val textRes: Int, val detail: String?)

private val ImportErrorSaver = listSaver<ImportError?, Any>(
    save = { error -> error?.let { listOf(it.textRes, it.detail ?: "") } ?: emptyList() },
    restore = { saved ->
        if (saved.isEmpty()) null else ImportError(saved[0] as Int, saved[1] as String)
    },
)

/**
 * The profile editor: a full page with three groups. Imported files are
 * discarded when the user leaves without saving.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ProfileEditorScreen(mode: EditorMode, profileId: String, onBack: () -> Unit) {
    val context = LocalContext.current
    // Scoped to this editor's navigation entry: the save state outlives the
    // composition across a rotation, and goes away when the editor is left.
    val saveState: ProfileEditorViewModel = viewModel()
    val profiles by ProfilesStore.profiles.collectAsStateWithLifecycle()
    val isNew = mode == EditorMode.NEW
    // The profile the editor was opened with, read once. The store rewrites the
    // current profile while the VPN is connected (host key pin, peer address,
    // lease reset); none of that may wipe what the user is typing, and the
    // draft is saved against this value, as the dialog editor did.
    //
    // After a process restart the store's list is still empty when this page is
    // first composed, so the snapshot is taken again once the list has loaded.
    val storeLoaded = isNew || profiles.isNotEmpty()
    val initial = remember(profileId, storeLoaded) {
        if (isNew) Profile(id = profileId, name = "", addr = "", user = "")
        else profiles.firstOrNull { it.id == profileId }
    }

    val snackbarHostState = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()
    var draft by rememberSaveable(stateSaver = EditorDraftSaver) {
        mutableStateOf(EditorDraft.from(initial ?: Profile(id = profileId, name = "", addr = "", user = "")))
    }
    // False only on a fresh open whose stored profile was not loaded yet; the
    // draft is then filled from the stored profile. It is saved, so a draft
    // restored after a process restart is kept as it was typed.
    var draftFilled by rememberSaveable { mutableStateOf(initial != null) }
    LaunchedEffect(initial) {
        if (!draftFilled && initial != null) {
            draft = EditorDraft.from(initial)
            draftFilled = true
        }
    }
    // Files copied into private storage during this editing session. A path
    // that was already part of the stored profile is never in these sets, so
    // it is never discarded here.
    var sessionKeys by rememberSaveable(stateSaver = SessionPathsSaver) { mutableStateOf(emptySet<String>()) }
    var sessionPacs by rememberSaveable(stateSaver = SessionPathsSaver) { mutableStateOf(emptySet<String>()) }
    var showErrors by remember { mutableStateOf(false) }
    var importingKey by remember { mutableStateOf(false) }
    var importingPac by remember { mutableStateOf(false) }
    var importError by rememberSaveable(stateSaver = ImportErrorSaver) { mutableStateOf<ImportError?>(null) }
    var showApps by remember { mutableStateOf(false) }
    var showDiscard by remember { mutableStateOf(false) }

    fun discardSessionKey(path: String) {
        sessionKeys = sessionKeys - path
        ProfilesStore.discardImportedFile(context, path)
    }

    fun discardSessionPac(path: String) {
        sessionPacs = sessionPacs - path
        ProfilesStore.discardImportedFile(context, path)
    }

    // Leave without saving: drop the files copied during this session. The
    // store also refuses any path a saved profile still references. A save in
    // flight is left to its own result: a recreated composition must not
    // delete a file the profile being saved is about to reference. Both flags
    // are kept by the ViewModel, so this also holds after a rotation. The
    // session files are handed over to it, so a save that fails after the
    // editor was left still discards them.
    DisposableEffect(Unit) {
        onDispose {
            if (!saveState.committed && !saveState.saving) {
                sessionKeys.forEach { ProfilesStore.discardImportedFile(context, it) }
                sessionPacs.forEach { ProfilesStore.discardImportedFile(context, it) }
            } else if (saveState.saving) {
                saveState.keepImportsForFailedSave(sessionKeys + sessionPacs)
            }
        }
    }

    val portValid = (draft.port.toIntOrNull() ?: 0) in 1..65535
    val addressValid = draft.addr.isNotBlank()
    val userValid = draft.user.isNotBlank()
    val valid = portValid && addressValid && userValid
    val dirty = initial != null && draft.differsFrom(initial, isNew)

    // While a save is in progress the editor is left at once, without the
    // "unsaved changes" dialog: the save goes on and its result is stored.
    fun leave() {
        if (dirty && !saveState.saving) showDiscard = true else onBack()
    }
    BackHandler(enabled = dirty && !saveState.saving) { showDiscard = true }

    // The editor can be left while it saves. A save that finishes after that
    // must not go back again, so the "saved, go back" action is given to the
    // ViewModel only while this page is composed.
    val currentOnBack by rememberUpdatedState(onBack)
    DisposableEffect(saveState) {
        saveState.setSavedAction { currentOnBack() }
        onDispose { saveState.clearSavedAction() }
    }

    // A failed save is shown once, from the state that outlives the
    // composition, so it is still shown after a rotation.
    val failure = saveState.failure
    LaunchedEffect(failure?.id) {
        if (failure != null) {
            val text = failure.reason?.let { context.getString(R.string.save_failed_reason, it) }
                ?: context.getString(R.string.could_not_save_profile)
            snackbarHostState.showSnackbar(text)
            saveState.failureShown()
        }
    }

    val keyLauncher = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri: Uri? ->
        if (uri != null) {
            scope.launch {
                importingKey = true
                importError = null
                try {
                    val file = importKeyFile(context, uri)
                    val replaced = draft.keyPath
                    draft = draft.copy(keyPath = file.absolutePath)
                    sessionKeys = sessionKeys + file.absolutePath
                    // The import replaced a file copied in this session.
                    if (replaced in sessionKeys && replaced != file.absolutePath) discardSessionKey(replaced)
                } catch (ce: CancellationException) {
                    throw ce
                } catch (e: Exception) {
                    importError = ImportError(R.string.could_not_import_key, e.message?.takeIf { it.isNotBlank() })
                } finally {
                    importingKey = false
                }
            }
        }
    }
    val pacLauncher = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri: Uri? ->
        if (uri != null) {
            scope.launch {
                importingPac = true
                importError = null
                try {
                    val file = importPacFile(context, uri)
                    val replaced = draft.pac
                    draft = draft.copy(pac = file.absolutePath)
                    sessionPacs = sessionPacs + file.absolutePath
                    if (replaced in sessionPacs && replaced != file.absolutePath) discardSessionPac(replaced)
                } catch (ce: CancellationException) {
                    throw ce
                } catch (e: Exception) {
                    importError = ImportError(R.string.could_not_import_pac, e.message?.takeIf { it.isNotBlank() })
                } finally {
                    importingPac = false
                }
            }
        }
    }

    fun save() {
        val profileBase = initial ?: return
        showErrors = true
        if (!valid || saveState.saving || importingKey || importingPac) return
        val profile = draft.toProfile(profileBase)
        if (!saveState.beginSave()) return
        val done: (Result<Unit>) -> Unit = { result ->
            if (result.isSuccess) {
                // The files the saved profile uses are kept; the imports it
                // no longer references are discarded.
                (sessionKeys - profile.keyfilePath).forEach { ProfilesStore.discardImportedFile(context, it) }
                (sessionPacs - profile.pac).forEach { ProfilesStore.discardImportedFile(context, it) }
                sessionKeys = emptySet()
                sessionPacs = emptySet()
            }
            // Goes back itself only while the editor is still shown.
            saveState.finishSave(result)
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
                    TextButton(onClick = { save() }, enabled = dirty && !saveState.saving && !importingKey && !importingPac) {
                        Text(stringResource(if (saveState.saving) R.string.saving else R.string.save))
                    }
                },
            )
            Column(
                modifier = Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(16.dp),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                if (initial == null) {
                    Text(stringResource(R.string.profile_not_found), color = MaterialTheme.colorScheme.error)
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
                        onClick = {
                            if (useKey) {
                                // Switching to the password drops a key file imported in this session.
                                val replaced = draft.keyPath
                                draft = draft.copy(keyPath = "")
                                if (replaced in sessionKeys) discardSessionKey(replaced)
                            }
                        },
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
                // A first-connect pin stored while this editor is open shows at
                // once; it does not touch the draft, and only the explicit
                // clear action removes it.
                val pin = profiles.firstOrNull { it.id == profileId }?.hostKeyPin ?: initial.hostKeyPin
                if (pin.isNotEmpty() && !draft.clearPin) {
                    Text(
                        text = stringResource(R.string.pinned_host_key, pin),
                        style = MaterialTheme.typography.bodyMedium,
                    )
                    TextButton(onClick = { draft = draft.copy(clearPin = true) }) { Text(stringResource(R.string.clear_pin)) }
                }
                importError?.let { error ->
                    val text = stringResource(error.textRes)
                    val detail = error.detail
                    Text(
                        text = if (detail.isNullOrEmpty()) text else "$text: $detail",
                        color = MaterialTheme.colorScheme.error,
                    )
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
                        onValueChange = { value ->
                            // Editing away from a file imported in this session drops it.
                            val replaced = draft.pac
                            draft = draft.copy(pac = value)
                            if (replaced != value && replaced in sessionPacs) discardSessionPac(replaced)
                        },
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
