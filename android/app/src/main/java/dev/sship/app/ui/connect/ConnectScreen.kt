package dev.sship.app.ui.connect

import android.app.Activity
import android.net.VpnService
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import dev.sship.app.Profile
import dev.sship.app.R
import dev.sship.app.VPN_CONSENT_GUIDANCE
import dev.sship.app.VpnController
import dev.sship.app.VpnState
import dev.sship.app.ui.common.PageScaffold
import dev.sship.app.ui.common.Routes
import dev.sship.mobile.Mobile
import dev.sship.app.ProfilesStore
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import org.json.JSONObject

/**
 * The connect page: the current profile, the status, one main button, the
 * problems that need the user, and the local address of the connection.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ConnectScreen(openTab: (String) -> Unit) {
    val context = LocalContext.current
    val state by VpnController.state.collectAsStateWithLifecycle()
    val profiles by ProfilesStore.profiles.collectAsStateWithLifecycle()
    val currentId by ProfilesStore.currentId.collectAsStateWithLifecycle()
    val current = profiles.firstOrNull { it.id == currentId }
    var now by remember { mutableLongStateOf(System.currentTimeMillis()) }
    LaunchedEffect(state is VpnState.Connected) {
        if (state is VpnState.Connected) {
            while (true) {
                now = System.currentTimeMillis()
                delay(30_000)
            }
        }
    }
    val view = remember(state, now, current != null) { connectView(state, now, current != null) }

    val snackbarHostState = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()
    fun notify(text: String) {
        scope.launch { snackbarHostState.showSnackbar(text) }
    }
    fun notifyRes(res: Int) = notify(context.getString(res))

    // VPN permission request: unchanged from the previous connect page.
    // Activity-result delivery can outlive this composition, so the exact
    // requested profile is persisted; the system's consent screen answers
    // with a result code, not a permission grant.
    var pendingProfileJson by rememberSaveable { mutableStateOf<String?>(null) }
    val consentLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.StartActivityForResult(),
    ) { result ->
        val approved = pendingProfileJson?.let { json ->
            runCatching { Profile.fromJson(JSONObject(json)) }.getOrNull()
        }
        if (result.resultCode == Activity.RESULT_OK && approved != null) {
            VpnController.connect(context, approved)
        } else {
            Mobile.addLog("app: VPN consent denied")
            VpnController.update(VpnState.Failed(VPN_CONSENT_GUIDANCE))
        }
        pendingProfileJson = null
    }
    fun connectWithConsent(profile: Profile) {
        val prepare = VpnService.prepare(context)
        if (prepare == null) {
            VpnController.connect(context, profile)
        } else {
            pendingProfileJson = profile.toJson().toString()
            consentLauncher.launch(prepare)
        }
    }

    var showProfileSheet by remember { mutableStateOf(false) }
    var showResetDialog by remember { mutableStateOf(false) }
    val clipboard = LocalClipboardManager.current

    PageScaffold(snackbarHostState = snackbarHostState) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState())
                .padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            current?.let { profile ->
                Card(modifier = Modifier.fillMaxWidth().clickable { showProfileSheet = true }) {
                    Row(
                        modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 12.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Column(modifier = Modifier.weight(1f)) {
                            Text(
                                text = stringResource(R.string.current_profile),
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                            Text(text = profile.displayName, style = MaterialTheme.typography.bodyLarge)
                        }
                        Text(
                            text = stringResource(R.string.switch_profile),
                            style = MaterialTheme.typography.labelLarge,
                            color = MaterialTheme.colorScheme.primary,
                        )
                    }
                }
            }

            Column(horizontalAlignment = Alignment.CenterHorizontally, modifier = Modifier.fillMaxWidth()) {
                Text(
                    text = stringResource(view.titleRes),
                    style = MaterialTheme.typography.headlineMedium,
                    fontWeight = FontWeight.SemiBold,
                    color = when (state) {
                        is VpnState.Connected -> MaterialTheme.colorScheme.primary
                        is VpnState.Failed -> MaterialTheme.colorScheme.error
                        else -> MaterialTheme.colorScheme.onSurface
                    },
                )
                detailText(view.detail)?.let {
                    Text(
                        text = it,
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(top = 4.dp),
                    )
                }
            }

            when (view.action) {
                PrimaryAction.CONNECT -> Button(
                    onClick = { current?.let(::connectWithConsent) },
                    enabled = view.actionEnabled && pendingProfileJson == null,
                    modifier = Modifier.fillMaxWidth(),
                ) { Text(stringResource(R.string.connect)) }
                PrimaryAction.RETRY -> Button(
                    onClick = { current?.let(::connectWithConsent) },
                    enabled = view.actionEnabled && pendingProfileJson == null,
                    modifier = Modifier.fillMaxWidth(),
                ) { Text(stringResource(R.string.retry)) }
                PrimaryAction.CANCEL -> OutlinedButton(
                    onClick = { VpnController.disconnect(context) },
                    modifier = Modifier.fillMaxWidth(),
                ) { Text(stringResource(R.string.cancel)) }
                PrimaryAction.DISCONNECT -> OutlinedButton(
                    onClick = { VpnController.disconnect(context) },
                    modifier = Modifier.fillMaxWidth(),
                ) { Text(stringResource(R.string.disconnect)) }
            }
            if (!view.actionEnabled) {
                Column(horizontalAlignment = Alignment.CenterHorizontally, modifier = Modifier.fillMaxWidth()) {
                    Text(
                        text = stringResource(R.string.no_profile_hint),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    TextButton(onClick = { openTab(Routes.PROFILES) }) {
                        Text(stringResource(R.string.no_profile_action))
                    }
                }
            }

            view.warnings.forEach { warning -> WarningCard(warning, openTab, onReset = { showResetDialog = true }) }
            if (view.moreWarnings > 0) {
                TextButton(onClick = { openTab(Routes.LOGS) }, modifier = Modifier.align(Alignment.End)) {
                    Text(stringResource(R.string.warning_more))
                }
            }

            // The address is shown once the server assigned one. The row is also
            // shown without an address when a reset can fix an address error,
            // so that the reset stays reachable when the warning is not listed.
            if (view.localAddress != null || view.canResetAddress) {
                val address = view.localAddress
                Card(modifier = Modifier.fillMaxWidth()) {
                    Column(modifier = Modifier.fillMaxWidth().padding(16.dp)) {
                        Text(
                            text = stringResource(R.string.local_address),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        Row(
                            modifier = Modifier.fillMaxWidth().padding(top = 4.dp),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Text(
                                text = address ?: "—",
                                style = MaterialTheme.typography.bodyLarge,
                                modifier = Modifier.weight(1f),
                            )
                            if (address != null) {
                                TextButton(onClick = {
                                    clipboard.setText(AnnotatedString(address))
                                    notifyRes(R.string.copied)
                                }) { Text(stringResource(R.string.copy)) }
                            }
                            TextButton(onClick = { showResetDialog = true }) { Text(stringResource(R.string.reset)) }
                        }
                    }
                }
            }
        }
    }

    if (showProfileSheet) {
        ModalBottomSheet(onDismissRequest = { showProfileSheet = false }) {
            LazyColumn(modifier = Modifier.padding(bottom = 24.dp)) {
                items(profiles, key = { it.id }) { profile ->
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable {
                                ProfilesStore.setCurrent(context, profile.id) { result ->
                                    result.exceptionOrNull()?.let {
                                        notify(context.getString(R.string.could_not_select_profile))
                                    }
                                }
                                showProfileSheet = false
                            }
                            .padding(horizontal = 16.dp, vertical = 14.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Column(modifier = Modifier.weight(1f)) {
                            Text(text = profile.displayName, style = MaterialTheme.typography.bodyLarge)
                            Text(
                                text = profile.addr,
                                style = MaterialTheme.typography.bodyMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                        if (profile.id == currentId) {
                            Text(
                                text = stringResource(R.string.profile_in_use),
                                style = MaterialTheme.typography.labelLarge,
                                color = MaterialTheme.colorScheme.primary,
                            )
                        }
                    }
                }
            }
        }
    }

    if (showResetDialog) {
        AlertDialog(
            onDismissRequest = { showResetDialog = false },
            title = { Text(stringResource(R.string.reset_address_title)) },
            text = { Text(stringResource(R.string.reset_address_text)) },
            confirmButton = {
                TextButton(onClick = {
                    VpnController.resetPeerLease(context)
                    showResetDialog = false
                }) { Text(stringResource(R.string.confirm)) }
            },
            dismissButton = {
                TextButton(onClick = { showResetDialog = false }) { Text(stringResource(R.string.not_now)) }
            },
        )
    }
}

/** The text under the status. Technical text is shown as it is. */
@Composable
private fun detailText(detail: ConnectDetail?): String? = when (detail) {
    null -> null
    is ConnectDetail.Profile -> stringResource(R.string.detail_profile, detail.name)
    is ConnectDetail.Attempt -> stringResource(R.string.detail_reconnect_attempt, detail.number)
    is ConnectDetail.Minutes -> stringResource(R.string.duration_minutes, detail.count)
    is ConnectDetail.Hours -> stringResource(R.string.duration_hours, detail.hours, detail.minutes)
    is ConnectDetail.Reason -> detail.text
}

/** One problem with a coloured bar on the left and a place to act on it. */
@Composable
private fun WarningCard(
    warning: ConnectWarning,
    openTab: (String) -> Unit,
    onReset: () -> Unit,
) {
    val colour = MaterialTheme.colorScheme.error
    Card(modifier = Modifier.fillMaxWidth()) {
        Row(modifier = Modifier.fillMaxWidth().heightIn(min = 56.dp)) {
            Box(modifier = Modifier.width(4.dp).heightIn(min = 56.dp).background(colour))
            Column(modifier = Modifier.weight(1f).padding(horizontal = 12.dp, vertical = 10.dp)) {
                Text(text = stringResource(warning.titleRes), style = MaterialTheme.typography.titleSmall)
                Text(
                    text = warning.body,
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            TextButton(
                onClick = {
                    when (warning.action) {
                        WarningAction.VIEW_LOGS -> openTab(Routes.LOGS)
                        WarningAction.UPDATE_APP -> openTab(Routes.SETTINGS)
                        WarningAction.RESET_ADDRESS -> onReset()
                    }
                },
            ) { Text(stringResource(actionLabel(warning.action))) }
        }
    }
}

private fun actionLabel(action: WarningAction): Int = when (action) {
    WarningAction.VIEW_LOGS -> R.string.action_view_logs
    WarningAction.UPDATE_APP -> R.string.action_update_app
    WarningAction.RESET_ADDRESS -> R.string.action_reset_address
}
