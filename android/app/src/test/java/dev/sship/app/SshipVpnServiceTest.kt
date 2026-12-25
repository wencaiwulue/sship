package dev.sship.app

import android.app.Application
import android.app.Service
import android.content.Intent
import androidx.test.core.app.ApplicationProvider
import kotlinx.coroutines.flow.filterIsInstance
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.After
import org.junit.Assert.assertFalse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class SshipVpnServiceTest {
    @After
    fun tearDown() {
        VpnController.update(VpnState.Disconnected)
    }

    @Test
    fun malformedConnectIntentTransitionsToFailedInsteadOfThrowing() = runBlocking {
        val controller = Robolectric.buildService(SshipVpnService::class.java).create()
        try {
            val intent = Intent(SshipVpnService.ACTION_CONNECT)
                .putExtra(SshipVpnService.EXTRA_PROFILE, "{not-json")

            val startResult = controller.get().onStartCommand(intent, 0, 1)

            assertEquals(Service.START_NOT_STICKY, startResult)
            val failed = withTimeout(5_000) {
                VpnController.state.filterIsInstance<VpnState.Failed>().first()
            }
            assertTrue(failed.reason.contains("Invalid profile", ignoreCase = true))
        } finally {
            controller.destroy()
        }
    }

    @Test
    fun tofuGenerationConflictsArePermanentAndActionable() {
        val service = SshipVpnService()
        val changed = ProfileGenerationMismatchException("profile-id")
        val deleted = ProfileNotFoundException("profile-id")

        assertFalse(service.isRetriable(changed))
        assertFalse(service.isRetriable(deleted))
        assertTrue(service.humanReason(changed).contains("reconnect", ignoreCase = true))
        assertTrue(service.humanReason(deleted).contains("reconnect", ignoreCase = true))
    }

    @Test
    fun stalePeerCallbackCannotUpdateNewerConnectGeneration() {
        val oldOwner = Any()
        val newOwner = Any()
        val currentIdentity = PeerCallbackIdentity(newOwner, "new-profile", generation = 2)
        val staleIdentity = PeerCallbackIdentity(oldOwner, "old-profile", generation = 1)
        val newerState = VpnState.Connected(
            profileName = "new-profile", since = 20,
            peerAddress = "198.18.0.20", peerError = null,
        )

        val updated = applyPeerStatus(
            newerState, currentIdentity, staleIdentity,
            address = "198.18.0.10", error = "stale failure",
        )

        assertEquals(newerState, updated)
    }

    @Test
    fun peerFailureUpdatesConnectedStatusWithoutReplacingVpnLifecycle() {
        val owner = Any()
        val identity = PeerCallbackIdentity(owner, "profile-id", generation = 1)
        val connected = VpnState.Connected("Phone", since = 20, peerAddress = "198.18.0.20")

        val updated = applyPeerStatus(
            connected, identity, identity, address = "", error = "duplicate_client: already active",
        )

        val peerState = updated as VpnState.Connected
        assertEquals(connected.since, peerState.since)
        assertEquals(null, peerState.peerAddress)
        assertEquals("duplicate_client: already active", peerState.peerError)
        assertFalse(peerState.peerErrorResettable)
    }

    @Test
    fun `reset is offered only for allocation errors`() {
        assertFalse(resettablePeerError("registration_failed: EOF"))
        assertTrue(resettablePeerError("duplicate_client: already registered"))
        assertTrue(resettablePeerError("address_conflict: preferred address taken"))
    }

    @Test
    fun `an expired lease offers reset`() {
        assertTrue(resettablePeerError("lease_expired: peer address lease expired: the server did not confirm a renewal"))
    }

    @Test
    fun `the first connectivity failure reconnects and later failures only warn`() {
        assertEquals(ConnectivityAction.IGNORE, connectivityAction(reconnected = false, healthy = true))
        assertEquals(ConnectivityAction.RECONNECT, connectivityAction(reconnected = false, healthy = false))
        assertEquals(ConnectivityAction.WARN, connectivityAction(reconnected = true, healthy = false))
        assertEquals(ConnectivityAction.RECOVERED, connectivityAction(reconnected = true, healthy = true))
    }

    @Test
    fun `a reconnect has no attempt limit but a fresh connect keeps five attempts`() {
        val service = SshipVpnService()
        assertTrue(service.shouldAttemptConnect(resumed = true, attempt = 1))
        assertTrue(service.shouldAttemptConnect(resumed = true, attempt = 5))
        assertTrue(service.shouldAttemptConnect(resumed = true, attempt = 500))
        assertTrue(service.shouldAttemptConnect(resumed = false, attempt = 5))
        assertFalse(service.shouldAttemptConnect(resumed = false, attempt = 6))
    }

    @Test
    fun `reconnect backoff doubles up to sixteen seconds`() {
        val service = SshipVpnService()
        assertEquals(2_000L, service.nextConnectBackoff(1_000L))
        assertEquals(16_000L, service.nextConnectBackoff(8_000L))
        assertEquals(16_000L, service.nextConnectBackoff(16_000L))
    }

    @Test
    fun `connectivity warning is shown on the connected state only`() {
        val connected = VpnState.Connected(profileName = "work", since = 1L)
        // The warning text comes from the string resources, so any text will do.
        val warning = "names cannot be resolved"
        // The helper returns the base type; the warning lives on Connected.
        val warned = applyConnectivityWarning(connected, warning) as VpnState.Connected
        assertEquals(warning, warned.connectivityWarning)
        val cleared = applyConnectivityWarning(warned, null) as VpnState.Connected
        assertEquals(null, cleared.connectivityWarning)
        val disconnected: VpnState = VpnState.Disconnected
        assertSame(disconnected, applyConnectivityWarning(disconnected, warning))
    }

    @Test
    fun `closed control stream explains compatibility instead of offering reset`() {
        val reason = peerErrorGuidance("decode control message: EOF")

        assertFalse(resettablePeerError(reason))
        assertTrue(reason.contains("the server closed the control stream"))
        assertTrue(reason.contains("sship version --check"))
        assertTrue(reason.contains("older server may not support peer sharing"))
        // Allocation rejections keep the server's reason; only EOF is reworded.
        assertTrue(peerErrorGuidance("address_conflict: taken").startsWith("address_conflict: taken"))
    }

    @Test
    fun `peer error carries resettable flag without replacing VPN lifecycle`() {
        val owner = Any()
        val identity = PeerCallbackIdentity(owner, "profile-id", generation = 1)
        val connected = VpnState.Connected("Phone", since = 20, peerAddress = "198.18.0.20")

        val updated = applyPeerStatus(
            connected, identity, identity, address = "", error = "duplicate_client: already active",
            resettable = true,
        ) as VpnState.Connected

        assertEquals(connected.since, updated.since)
        assertTrue(updated.peerErrorResettable)
    }

    @Test
    fun `compatibility warning is visible without blocking connection`() {
        val warning = compatibilityWarning("v1.2.3", "incompatible")
        assertTrue(warning.contains("1.2.3"))
        assertTrue(warning.contains("Upgrade the server"))
    }

    @Test
    fun `compatible or unknown server produces no warning`() {
        assertEquals("", compatibilityWarning("v1.2.3", "compatible"))
        assertEquals("", compatibilityWarning("", "unknown"))
    }

    @Test
    fun `release builds pass their release tag to auto-install`() {
        assertEquals("v1.3.0", autoInstallReleaseTag("v1.3.0+202612071530"))
        assertEquals("v1.3.0", autoInstallReleaseTag("v1.3.0"))
    }

    @Test
    fun `unreleased version names fall back to latest for auto-install`() {
        assertEquals("latest", autoInstallReleaseTag("0.0.0-dev"))
        assertEquals("latest", autoInstallReleaseTag(""))
    }

    @Test
    fun `pre-release tags fall back to latest for auto-install`() {
        assertEquals("latest", autoInstallReleaseTag("v1.3.0-rc1"))
        assertEquals("latest", autoInstallReleaseTag("v1.3.0-rc1+202612071530"))
    }

    @Test
    fun tappingTheStatusNotificationOpensTheApp() {
        val controller = Robolectric.buildService(SshipVpnService::class.java).create()
        try {
            val notification = controller.get().buildNotification("Connected")
            // Without a content intent the system ignores a tap on the
            // notification; only the Disconnect action worked.
            assertNotNull(notification.contentIntent)
            // What the system would start when the notification is tapped.
            notification.contentIntent.send(controller.get(), 0, Intent())
            val opened = shadowOf(ApplicationProvider.getApplicationContext<Application>())
                .nextStartedActivity
            assertEquals(MainActivity::class.java.name, opened?.component?.className)
        } finally {
            controller.destroy()
        }
    }
}
