package dev.sship.app

import android.content.Context
import android.content.Intent
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow

internal const val VPN_CONSENT_GUIDANCE =
    "VPN permission denied — open Android Settings → Network → VPN and allow sship"

sealed interface VpnState {
    data object Disconnected : VpnState
    data class Preparing(val profileName: String) : VpnState
    data class Connecting(val profileName: String) : VpnState
    data class Connected(
        val profileName: String,
        val since: Long,
        val peerAddress: String? = null,
        val peerError: String? = null,
        // Informational: the server release is incompatible with this app.
        // The VPN stays connected; null when compatible or unknown.
        val compatibilityWarning: String? = null,
        // Shown while the tunnel is up but names cannot be resolved through
        // the server, after the one automatic reconnect. Cleared on recovery.
        val connectivityWarning: String? = null,
        // True only when forgetting the local peer lease can resolve peerError
        // (the server rejected the allocation).
        val peerErrorResettable: Boolean = false,
    ) : VpnState
    data class Reconnecting(val profileName: String, val attempt: Int) : VpnState
    data class Failed(val reason: String) : VpnState
}

object VpnController {
    private val _state = MutableStateFlow<VpnState>(VpnState.Disconnected)
    val state: StateFlow<VpnState> = _state

    // Runs whenever the connection state changes. The service installs a
    // hook that asks the engine to write out held log lines, so that a
    // disconnect or a failed reconnect is on disk right away. Unit tests
    // leave it empty because they cannot call into Go. SshipVpnService owns
    // the hook and never uninstalls it: once installed, it stays in place for
    // the life of the process.
    @Volatile
    internal var onStateChange: () -> Unit = {}

    internal fun update(s: VpnState) {
        onStateChange()
        _state.value = s
    }

    fun connect(ctx: Context, profile: Profile) {
        ctx.startService(
            Intent(ctx, SshipVpnService::class.java)
                .setAction(SshipVpnService.ACTION_CONNECT)
                .putExtra(SshipVpnService.EXTRA_PROFILE, profile.toJson().toString())
        )
    }

    fun disconnect(ctx: Context) {
        ctx.startService(Intent(ctx, SshipVpnService::class.java).setAction(SshipVpnService.ACTION_DISCONNECT))
    }

    fun resetPeerLease(ctx: Context) {
        ctx.startService(
            Intent(ctx, SshipVpnService::class.java).setAction(SshipVpnService.ACTION_RESET_PEER_LEASE),
        )
    }
}
