package dev.sship.app.ui.connect

import dev.sship.app.R
import dev.sship.app.VpnState

/** What the one main button of the connect page does. */
enum class PrimaryAction { CONNECT, CANCEL, DISCONNECT, RETRY }

/** The small line under the status. Text that is not a resource is shown as it is. */
sealed interface ConnectDetail {
    data class Profile(val name: String) : ConnectDetail
    data class Attempt(val number: Int) : ConnectDetail
    data class Minutes(val count: Long) : ConnectDetail
    data class Hours(val hours: Long, val minutes: Long) : ConnectDetail
    data class Reason(val text: String) : ConnectDetail
}

/** Where the button of a problem leads. */
enum class WarningAction { VIEW_LOGS, UPDATE_APP, RESET_ADDRESS }

/** One problem on the connect page. The body is the technical text from the engine. */
data class ConnectWarning(
    val titleRes: Int,
    val body: String,
    val action: WarningAction,
)

/** Everything the connect page shows, derived from the connection state. */
data class ConnectView(
    val titleRes: Int,
    val detail: ConnectDetail?,
    val action: PrimaryAction,
    val actionEnabled: Boolean,
    val warnings: List<ConnectWarning>,
    val moreWarnings: Int,
    val localAddress: String?,
    val canResetAddress: Boolean,
)

/** The largest number of problems listed on the page. */
const val MAX_LISTED_WARNINGS = 2

/**
 * Turns the connection state into what the page shows. [nowMillis] is passed
 * in so that the duration can be tested with a fixed time.
 */
fun connectView(state: VpnState, nowMillis: Long, hasProfile: Boolean): ConnectView {
    val (titleRes, action) = when (state) {
        VpnState.Disconnected -> R.string.status_disconnected to PrimaryAction.CONNECT
        is VpnState.Preparing, is VpnState.Connecting -> R.string.status_connecting to PrimaryAction.CANCEL
        is VpnState.Connected -> R.string.status_connected to PrimaryAction.DISCONNECT
        is VpnState.Reconnecting -> R.string.status_reconnecting to PrimaryAction.DISCONNECT
        is VpnState.Failed -> R.string.status_failed to PrimaryAction.RETRY
    }
    val detail = when (state) {
        is VpnState.Preparing -> ConnectDetail.Profile(state.profileName)
        is VpnState.Connecting -> ConnectDetail.Profile(state.profileName)
        is VpnState.Connected -> connectedDuration(nowMillis, state.since)
        is VpnState.Reconnecting -> ConnectDetail.Attempt(state.attempt)
        is VpnState.Failed -> ConnectDetail.Reason(state.reason)
        VpnState.Disconnected -> null
    }
    val connected = state as? VpnState.Connected
    val warnings = buildList {
        connected?.compatibilityWarning?.let {
            add(ConnectWarning(R.string.warning_version_title, it, WarningAction.UPDATE_APP))
        }
        connected?.connectivityWarning?.let {
            add(ConnectWarning(R.string.warning_dns_title, it, WarningAction.VIEW_LOGS))
        }
        connected?.peerError?.let { error ->
            val action = if (connected.peerErrorResettable) WarningAction.RESET_ADDRESS else WarningAction.VIEW_LOGS
            add(ConnectWarning(R.string.warning_peer_title, error, action))
        }
    }
    // Only a profile can be connected, and a failed attempt leaves nothing to retry without one.
    val canAct = when (state) {
        VpnState.Disconnected, is VpnState.Failed -> hasProfile
        else -> true
    }
    return ConnectView(
        titleRes = titleRes,
        detail = detail,
        action = action,
        actionEnabled = canAct,
        warnings = warnings.take(MAX_LISTED_WARNINGS),
        moreWarnings = (warnings.size - MAX_LISTED_WARNINGS).coerceAtLeast(0),
        localAddress = connected?.peerAddress,
        canResetAddress = connected?.peerErrorResettable == true,
    )
}

/** Time since the connection was established, in minutes or in hours and minutes. */
fun connectedDuration(nowMillis: Long, sinceMillis: Long): ConnectDetail? {
    val minutes = ((nowMillis - sinceMillis) / 60_000L).coerceAtLeast(0L)
    return if (minutes < 60) {
        ConnectDetail.Minutes(minutes)
    } else {
        ConnectDetail.Hours(minutes / 60, minutes % 60)
    }
}
