package dev.sship.app.ui.connect

import dev.sship.app.R
import dev.sship.app.VpnState
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ConnectDisplayTest {

    private val now = 1_000_000_000L
    private val minute = 60_000L

    @Test
    fun `disconnected offers connect`() {
        val view = connectView(VpnState.Disconnected, now, hasProfile = true)
        assertEquals(R.string.status_disconnected, view.titleRes)
        assertEquals(PrimaryAction.CONNECT, view.action)
        assertTrue(view.actionEnabled)
        assertNull(view.detail)
        assertTrue(view.warnings.isEmpty())
        assertNull(view.localAddress)
    }

    @Test
    fun `without a profile the connect button is disabled`() {
        val view = connectView(VpnState.Disconnected, now, hasProfile = false)
        assertEquals(PrimaryAction.CONNECT, view.action)
        assertFalse(view.actionEnabled)
    }

    @Test
    fun `connecting offers cancel`() {
        for (state in listOf(VpnState.Preparing("work"), VpnState.Connecting("work"))) {
            val view = connectView(state, now, hasProfile = true)
            assertEquals(R.string.status_connecting, view.titleRes)
            assertEquals(ConnectDetail.Profile("work"), view.detail)
            assertEquals(PrimaryAction.CANCEL, view.action)
        }
    }

    @Test
    fun `connected offers disconnect and shows the address`() {
        val state = VpnState.Connected(profileName = "work", since = now - 5 * minute, peerAddress = "198.19.0.2")
        val view = connectView(state, now, hasProfile = true)
        assertEquals(R.string.status_connected, view.titleRes)
        assertEquals(ConnectDetail.Minutes(5), view.detail)
        assertEquals(PrimaryAction.DISCONNECT, view.action)
        assertEquals("198.19.0.2", view.localAddress)
    }

    @Test
    fun `duration uses minutes up to 59 and hours from one hour`() {
        assertEquals(ConnectDetail.Minutes(0), connectedDuration(now, now - 1))
        assertEquals(ConnectDetail.Minutes(59), connectedDuration(now, now - 60 * minute + 1))
        assertEquals(ConnectDetail.Hours(1, 0), connectedDuration(now, now - 60 * minute))
        assertEquals(ConnectDetail.Hours(2, 5), connectedDuration(now, now - 125 * minute))
    }

    @Test
    fun `a clock before the connect time shows zero`() {
        assertEquals(ConnectDetail.Minutes(0), connectedDuration(now, now + minute))
    }

    @Test
    fun `reconnecting shows the attempt`() {
        val view = connectView(VpnState.Reconnecting("work", 3), now, hasProfile = true)
        assertEquals(R.string.status_reconnecting, view.titleRes)
        assertEquals(ConnectDetail.Attempt(3), view.detail)
        assertEquals(PrimaryAction.DISCONNECT, view.action)
    }

    @Test
    fun `failed offers retry and shows the reason unchanged`() {
        val view = connectView(VpnState.Failed("ssh: handshake failed"), now, hasProfile = true)
        assertEquals(R.string.status_failed, view.titleRes)
        assertEquals(ConnectDetail.Reason("ssh: handshake failed"), view.detail)
        assertEquals(PrimaryAction.RETRY, view.action)
    }

    @Test
    fun `warnings keep their order and only two are listed`() {
        val state = VpnState.Connected(
            profileName = "work",
            since = now,
            peerError = "server rejected the address",
            compatibilityWarning = "Upgrade the server",
            connectivityWarning = "names cannot be resolved",
            peerErrorResettable = true,
        )
        val view = connectView(state, now, hasProfile = true)
        assertEquals(
            listOf(WarningAction.UPDATE_APP, WarningAction.VIEW_LOGS, WarningAction.RESET_ADDRESS),
            view.warnings.map { it.action } + view.moreWarnings,
        )
        assertEquals(2, view.warnings.size)
        assertEquals(1, view.moreWarnings)
        assertEquals("Upgrade the server", view.warnings[0].body)
        assertTrue(view.canResetAddress)
    }

    @Test
    fun `a peer error that a reset cannot fix leads to the logs`() {
        val state = VpnState.Connected(profileName = "work", since = now, peerError = "stale lease")
        val view = connectView(state, now, hasProfile = true)
        assertEquals(WarningAction.VIEW_LOGS, view.warnings.single().action)
        assertFalse(view.canResetAddress)
    }
}
