package dev.sship.app

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.VpnService
import android.os.Build
import android.os.ParcelFileDescriptor
import dev.sship.mobile.Engine
import dev.sship.mobile.EventListener
import dev.sship.mobile.Mobile
import dev.sship.mobile.MobileConfig
import dev.sship.mobile.SocketProtector
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import org.json.JSONObject
import java.io.IOException

/** Identity captured by each Go listener; owner comparison is referential. */
internal class PeerCallbackIdentity(
    val owner: Any,
    val profileId: String,
    val generation: Long,
)

internal fun isCurrentPeerCallback(
    current: PeerCallbackIdentity?,
    callback: PeerCallbackIdentity,
): Boolean = current != null && current.owner === callback.owner &&
    current.profileId == callback.profileId && current.generation == callback.generation

internal fun applyPeerStatus(
    state: VpnState,
    current: PeerCallbackIdentity?,
    callback: PeerCallbackIdentity,
    address: String,
    error: String,
    resettable: Boolean = false,
): VpnState {
    if (!isCurrentPeerCallback(current, callback)) {
        return state
    }
    val connected = state as? VpnState.Connected ?: return state
    return connected.copy(
        peerAddress = address.ifEmpty { null },
        peerError = error.ifEmpty { null },
        peerErrorResettable = error.isNotEmpty() && resettable,
    )
}

/**
 * Forgetting the local lease helps when the server rejected the address
 * allocation, and after a lease expired: reconnecting with a fresh request
 * recovers both. A closed control stream or an unknown error would recur on
 * the next registration, so Reset is not offered for them.
 */
internal fun resettablePeerError(errorMessage: String): Boolean =
    errorMessage.contains("duplicate_client:", ignoreCase = true) ||
        errorMessage.contains("address_conflict:", ignoreCase = true) ||
        errorMessage.contains("lease_expired:", ignoreCase = true)

/**
 * Rewords the one peer error the raw message cannot explain: the server
 * accepted the session but closed the registration stream, which is what an
 * older server without peer sharing does. Every other reason is shown as is.
 */
internal fun peerErrorGuidance(errorMessage: String): String =
    if (errorMessage.contains("EOF", ignoreCase = true)) {
        "Peer registration failed: the server closed the control stream.\n" +
            "Check client/server compatibility with `sship version --check`.\n" +
            "An older server may not support peer sharing."
    } else {
        errorMessage
    }

/**
 * Describes an incompatible server in user terms. Empty for a compatible or
 * unknown server: the result is advisory and never blocks the connection.
 */
internal fun compatibilityWarning(serverVersion: String, compatibility: String): String {
    if (compatibility != "incompatible") return ""
    val version = serverVersion.ifEmpty { "unknown version" }
    return "Server $version is not compatible with this app version. " +
        "Upgrade the server (`sship upgrade` on the server host) or install a matching app release."
}

/**
 * Log line for a tunnel that is up while name resolution through the server
 * fails. The user is shown `connectivity_warning` in the phone's language.
 */
internal const val CONNECTIVITY_WARNING =
    "Connected to the server, but name resolution through the tunnel fails"

/**
 * Log text for a denied VPN permission. The user is shown
 * `vpn_consent_guidance` in the phone's language instead.
 */
private const val VPN_PERMISSION_DENIED_GUIDANCE =
    "VPN permission denied — open Android Settings → Network → VPN and allow sship"

/** What the service does with one connectivity report from the engine. */
internal enum class ConnectivityAction { IGNORE, RECONNECT, WARN, RECOVERED }

/**
 * The first failure of an outage reconnects once, like a dropped tunnel.
 * Later failures keep the session and show a warning. A recovery clears the
 * warning and re-arms the automatic reconnect.
 */
internal fun connectivityAction(reconnected: Boolean, healthy: Boolean): ConnectivityAction = when {
    healthy && !reconnected -> ConnectivityAction.IGNORE
    healthy -> ConnectivityAction.RECOVERED
    !reconnected -> ConnectivityAction.RECONNECT
    else -> ConnectivityAction.WARN
}

/** Shows or clears the connectivity warning on a connected state. */
internal fun applyConnectivityWarning(state: VpnState, warning: String?): VpnState {
    val connected = state as? VpnState.Connected ?: return state
    return connected.copy(connectivityWarning = warning)
}

private val releaseTagPattern = Regex("^v[0-9]+\\.[0-9]+\\.[0-9]+")

/**
 * Version server auto-install should fetch. A release build names its release
 * tag; any other versionName (debug and CI builds use "0.0.0-dev") is not a
 * tag the release assets are published under, so auto-install resolves the
 * newest release instead, as it did before the tag came from the version.
 * Only an exact vX.Y.Z tag counts: pre-release tags such as v1.3.0-rc1 fall
 * back to "latest", matching the stable-only release policy of auto-install.
 */
internal fun autoInstallReleaseTag(appVersion: String): String {
    val tag = appVersion.substringBefore('+')
    return if (releaseTagPattern.matches(tag)) tag else "latest"
}

class SshipVpnService : VpnService() {

    companion object {
        const val ACTION_CONNECT = "dev.sship.app.CONNECT"
        const val ACTION_DISCONNECT = "dev.sship.app.DISCONNECT"
        const val ACTION_RESET_PEER_LEASE = "dev.sship.app.RESET_PEER_LEASE"
        const val EXTRA_PROFILE = "profile"
        private const val CHANNEL_ID = "sship-vpn"
        private const val NOTIFICATION_ID = 1

        // The same MTU goes to VpnService.Builder.setMtu (the Android-side
        // authority — the app puts no caps on the system interface) and to
        // the engine (TUN device + gVisor link MTU): frames larger than
        // the device MTU are dropped silently by the kernel.
        // The fd path uses a no-PI adapter (raw IP, no netlink monitor and
        // no setMTU ioctl), so Builder.setMtu is the only MTU authority.
        private const val MTU = 1500

        // Reconnect policy: a first connection makes at most five attempts,
        // the first one immediate, then waits that double from 1s. A
        // reconnect has no attempt limit and keeps doubling the wait up to
        // 16s. Permanent failures return immediately.
        private const val BASE_BACKOFF_MS = 1_000L
        private const val MAX_BACKOFF_MS = 16_000L
        private const val MAX_ATTEMPTS = 5

        // The engine reports this reason when the session ended via Stop()
        // (user-initiated) — no reconnect for it.
        private const val REASON_STOPPED = "stopped"
    }

    // Confined dispatcher: engine/profile are touched from the connect loop,
    // teardown, and Go event callbacks. limitedParallelism(1) serializes active
    // state access; transitionMutex also serializes lifecycle transitions across
    // Stop suspension. Blocking JNI prepare calls run on Dispatchers.IO so
    // Disconnect/replacement Connect can run here and Stop the published
    // engine immediately rather than queueing behind SSH setup.
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default.limitedParallelism(1))
    private val transitionMutex = Mutex()

    private var engine: Engine? = null
    private var profile: Profile? = null
    private var connectJob: Job? = null
    // Changes only when a Connect/Disconnect cycle is replaced. TOFU updates
    // the mutable profile fields without changing this supersession token.
    private var connectGeneration = 0L
    private var peerAddress: String? = null
    private var peerError: String? = null

    // True once the current outage caused an automatic reconnect. Reset by a
    // recovery and by a user-initiated connect, so each outage reconnects once.
    private var connectivityReconnected = false

    // Protects the app's own sockets (SSH, PAC-direct) from being routed
    // into the VPN — the classic Android VPN routing loop. gomobile turns
    // the Go `error` return of the interface method into `throws
    // Exception`, so failures are thrown, not returned.
    private val protector = object : SocketProtector {
        override fun protect(fd: Int) {
            // Qualified: an unqualified protect(fd) would resolve to this
            // very method — the object's own member shadows the service's.
            if (!this@SshipVpnService.protect(fd)) {
                throw IOException("vpn protect failed for fd $fd")
            }
        }
    }

    // Callbacks arrive on a mobile-owned goroutine. Each connect cycle gets
    // its own listener so a dying engine cannot act on a newer cycle.
    private fun listenerFor(owner: Engine, p: Profile, generation: Long) = object : EventListener {
        override fun onConnected() { /* state handled in the connect flow */ }

        override fun onDisconnected(reason: String) {
            scope.launch { handleDisconnect(owner, p, generation, reason) }
        }

        override fun onPeerUpdate(address: String, errorMessage: String) {
            scope.launch { handlePeerUpdate(owner, p, generation, address, errorMessage) }
        }

        override fun onConnectivity(healthy: Boolean) {
            scope.launch { handleConnectivity(owner, p, generation, healthy) }
        }
    }

    override fun onCreate() {
        super.onCreate()
        // The service can be started by the system without the activity.
        // A unit test has no Go library: the install fails there and the
        // hook stays empty, so no state change calls into Go.
        if (installLogFiles(applicationContext)) {
            VpnController.onStateChange = { requestLogFlush() }
        }
        createChannel()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_CONNECT -> {
                val raw = intent.getStringExtra(EXTRA_PROFILE)
                if (raw != null) {
                    val p = try {
                        Profile.fromJson(JSONObject(raw))
                    } catch (e: Exception) {
                        // Intent extras cross a process/service boundary and can
                        // be stale or corrupt. Never let schema/JSON exceptions
                        // escape onto Android's main thread.
                        val reason = "Invalid profile data; edit and save the profile again"
                        startAsForeground(getString(R.string.status_failed))
                        scope.launch { failConnect(reason) }
                        return START_NOT_STICKY
                    }
                    startAsForeground(getString(R.string.notification_connecting, p.displayName))
                    scope.launch { replaceConnectCycle(p) }
                } else {
                    startPersistedConnect()
                }
            }
            ACTION_DISCONNECT -> {
                scope.launch { disconnect() }
                return START_NOT_STICKY
            }
            ACTION_RESET_PEER_LEASE -> {
                scope.launch { resetPeerLease() }
            }
            else -> startPersistedConnect()
        }
        return START_STICKY
    }

    /**
     * Android's always-on lifecycle may start the service with a null intent or
     * without our app-authored extra, after boot or process death. ProfilesStore
     * is process-independent and can load directly without MainActivity.
     */
    private fun startPersistedConnect() {
        Mobile.addLog("app: system/always-on start; loading saved profile")
        startAsForeground(getString(R.string.notification_connecting_no_profile))
        scope.launch {
            ProfilesStore.load(applicationContext)
            // load() selects the persisted current id and already falls back to
            // the first profile when that selection is missing or stale.
            val p = ProfilesStore.current()
            if (p == null) {
                val reason = "No saved profile is available for always-on VPN"
                VpnController.update(VpnState.Failed(reason))
                notify(reason)
                stopSelf()
                return@launch
            }
            notify(getString(R.string.notification_connecting, p.displayName))
            replaceConnectCycle(p)
        }
    }

    /** Runs only on the service's confined dispatcher. */
    private suspend fun replaceConnectCycle(p: Profile) {
        transitionMutex.withLock {
            // A new connect intent (profile switch, manual retry after Failed, or
            // always-on restart) supersedes whatever cycle is running.
            connectJob?.cancel()
            val generation = ++connectGeneration
            connectivityReconnected = false
            teardown()
            if (generation != connectGeneration) return@withLock
            profile = p
            connectJob = scope.launch { connectWithRetry(p, generation, resumed = false) }
        }
    }

    /** End a malformed-intent cycle without crashing or retrying stale data. */
    private suspend fun failConnect(reason: String) {
        transitionMutex.withLock {
            connectJob?.cancel()
            val generation = ++connectGeneration
            connectivityReconnected = false
            profile = null
            teardown()
            if (generation != connectGeneration) return@withLock
            VpnController.update(VpnState.Failed(reason))
            notify(getString(R.string.notification_failed, reason))
            stopForeground(STOP_FOREGROUND_REMOVE)
            stopSelf()
        }
    }

    /** Runs only on the service's confined dispatcher. */
    private suspend fun disconnect() {
        Mobile.addLog("app: disconnect requested")
        transitionMutex.withLock {
            connectJob?.cancel()
            val generation = ++connectGeneration
            connectivityReconnected = false
            profile = null
            teardown()
            if (generation != connectGeneration) return@withLock
            VpnController.update(VpnState.Disconnected)
            stopForeground(STOP_FOREGROUND_REMOVE)
            stopSelf()
        }
    }

    /** Invalidate old callbacks, clear durable lease state, then reconnect. */
    private suspend fun resetPeerLease() {
        Mobile.addLog("app: peer lease reset requested")
        transitionMutex.withLock {
            val current = profile ?: return@withLock
            connectJob?.cancel()
            val generation = ++connectGeneration
            connectivityReconnected = false
            engine?.resetPeerLease()
            teardown()
            if (generation != connectGeneration) return@withLock
            val cleared = ProfilesStore.resetPeerLease(applicationContext, current.id).fold(
                onSuccess = { it },
                onFailure = {
                    val reason = "Could not reset local peer address: ${it.message ?: it}"
                    Mobile.addLog("app: $reason")
                    VpnController.update(VpnState.Failed(reason))
                    notify(reason)
                    return@withLock
                },
            )
            profile = cleared
            peerAddress = null
            peerError = null
            connectJob = scope.launch { connectWithRetry(cleared, generation, resumed = false) }
        }
    }

    private fun isCurrentCycle(p: Profile, generation: Long): Boolean =
        profile?.id == p.id && connectGeneration == generation

    private fun currentPeerIdentity(): PeerCallbackIdentity? {
        val owner = engine ?: return null
        val id = profile?.id ?: return null
        return PeerCallbackIdentity(owner, id, connectGeneration)
    }

    /**
     * The single reconnect loop. A fresh connect (`resumed = false`) tries
     * once immediately and then retries at most [MAX_ATTEMPTS] times in total.
     * After a drop (`resumed = true`) there is no attempt limit: every attempt
     * is preceded by the backoff delay and a Reconnecting state, for as long
     * as the failure may heal by itself, until the user disconnects.
     * Authentication, consent, refused connections, and permanent
     * configuration failures break out immediately — they do not self-heal.
     */
    private suspend fun connectWithRetry(p: Profile, generation: Long, resumed: Boolean) {
        var attempt = 1
        var backoffMs = BASE_BACKOFF_MS
        var immediate = !resumed
        var last: Exception? = null
        while (shouldAttemptConnect(resumed, attempt)) {
            // A queued profile switch supersedes this loop even if its job
            // cancellation arrived while a blocking JNI call was in flight.
            // Host-key pinning only updates fields; it is not a profile switch.
            if (!isCurrentCycle(p, generation)) return
            val attemptProfile = profile ?: return
            if (immediate) {
                immediate = false
            } else {
                VpnController.update(VpnState.Reconnecting(attemptProfile.displayName, attempt))
                delay(backoffMs)
                backoffMs = nextConnectBackoff(backoffMs)
                if (!isCurrentCycle(p, generation)) return
            }
            val err = connectOnce(attemptProfile, generation)
            if (err == null) return
            last = err
            Mobile.addLog("app: connect attempt $attempt failed: ${humanReason(err)}")
            if (!isRetriable(err)) break
            attempt++
        }
        if (!isCurrentCycle(p, generation)) return
        val reason = if (last == null || isRetriable(last)) {
            "reconnect failed after $MAX_ATTEMPTS attempts: ${last?.let { humanReason(it) } ?: "unknown error"}"
        } else {
            // Technical text, except the VPN permission guidance, which the
            // user reads in the phone's language.
            displayReason(last)
        }
        VpnController.update(VpnState.Failed(reason))
        notify(getString(R.string.notification_failed, reason))
    }

    /**
     * One full connect cycle: Prepare (SSH dial, sockets protected) →
     * VpnService.Builder → establish → Start. Returns null on success
     * (state == Connected) or the failure exception for the caller to
     * classify.
     */
    private suspend fun connectOnce(p: Profile, generation: Long): Exception? {
        VpnController.update(VpnState.Preparing(p.displayName))
        peerAddress = null
        peerError = null
        val eng = Engine()
        // Publish before the blocking bridge call: disconnect/revoke and a
        // replacement profile must be able to Stop this exact engine. The
        // engine reference is this cycle's stale-result token.
        engine = eng
        var fd: ParcelFileDescriptor? = null
        try {
            val dns = withContext(Dispatchers.IO) {
                eng.prepare(mobileConfig(p), protector)
            }
            // A superseded/cancelled cycle must not proceed to establish,
            // even if Prepare returned successfully after Stop was requested.
            currentCoroutineContext().ensureActive()
            if (engine !== eng || !isCurrentCycle(p, generation)) {
                throw CancellationException("VPN connect cycle superseded")
            }
            val activeProfile = trustHostKeyOnFirstUse(p, eng)
            if (engine === eng && isCurrentCycle(p, generation)) {
                // Keep reconnects in this service session pinned too; the durable
                // store was already updated by trustHostKeyOnFirstUse.
                profile = activeProfile
            }
            currentCoroutineContext().ensureActive()
            if (engine !== eng || !isCurrentCycle(p, generation)) {
                throw CancellationException("VPN connect cycle superseded")
            }
            // Advisory only: an incompatible or unknown server version is
            // reported on the Connected screen and never fails the tunnel.
            val compatibility = compatibilityWarning(eng.serverVersion(), eng.serverCompatibility())
                .ifEmpty { null }
            VpnController.update(VpnState.Connecting(activeProfile.displayName))
            // IP-version selection (per profile) + server capability fallback:
            // a server without IPv6 (common on IPv4-only VPSes) cannot reach
            // v6 targets at all — dual-stack silently degrades to IPv4-only
            // instead of black-holing v6 flows; an explicit ipv6-only profile
            // is rejected as unworkable.
            val effectiveStack = when {
                activeProfile.stack == "ipv6" && !eng.remoteIPv6() ->
                    return IOException("server has no IPv6 connectivity; ipv6-only mode cannot work")
                activeProfile.stack == "dual" && !eng.remoteIPv6() -> {
                    dev.sship.mobile.Mobile.addLog("app: server has no IPv6 connectivity; using IPv4 only")
                    "ipv4"
                }
                else -> activeProfile.stack
            }
            val builder = Builder()
                .setSession("sship")
                .setMtu(MTU)
                .apply {
                    if (effectiveStack != "ipv6") addAddress("223.253.0.1", 32)
                    if (effectiveStack != "ipv4") addAddress("efff:ffff:ffff:ffff:ffff:ffff:ffff:8888", 128)
                }
                .apply {
                    // Keep Android's full-tunnel routes. Peer snapshots are read
                    // without host-route installation (RouteDevice is empty).
                    if (effectiveStack != "ipv6") addRoute("0.0.0.0", 0)
                    if (effectiveStack != "ipv4") addRoute("::", 0)
                }
                .addDisallowedApplication(packageName)
                .apply {
                    // Per-app VPN bypass: excluded packages (e.g. banking apps
                    // that refuse to work behind a VPN) route entirely outside
                    // the tunnel — this is what makes Alipay stop warning.
                    activeProfile.excludedApps.forEach { addDisallowedApplication(it) }
                }
                .setConfigureIntent(
                    PendingIntent.getActivity(
                        this, 0, Intent(this, MainActivity::class.java),
                        PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
                    )
                )
            // prepare returns the remote resolv.conf servers, comma-joined
            // (gomobile cannot bind []string).
            dns.split(',').map { it.trim() }.filter { it.isNotEmpty() }
                .forEach { builder.addDnsServer(it) }
            fd = builder.establish() ?: run {
                // Permission denied: no fd exists, but the SSH session the
                // prepare phase opened must be released too.
                cleanupFailedCycle(eng, null)
                return VpnPermissionDeniedException()
            }
            // Transfer the original descriptor to Go before every Start call.
            // From detachFd onward Go closes it on constructor/Start failure and
            // owns it on success; Kotlin retains no closeable raw-fd wrapper.
            val rawFd = fd.detachFd()
            fd = null
            eng.start(rawFd, MTU, listenerFor(eng, activeProfile, generation))
            currentCoroutineContext().ensureActive()
            engine = eng
            VpnController.update(
                VpnState.Connected(
                    activeProfile.displayName, System.currentTimeMillis(), peerAddress, peerError,
                    compatibilityWarning = compatibility,
                ),
            )
            Mobile.addLog("app: VPN connected")
            notify(getString(R.string.notification_connected, activeProfile.displayName))
            return null
        } catch (ce: CancellationException) {
            cleanupFailedCycle(eng, fd)
            throw ce
        } catch (e: Exception) {
            cleanupFailedCycle(eng, fd)
            return e
        }
    }

    /** Persist the first accepted key so every later connection must match it. */
    private suspend fun trustHostKeyOnFirstUse(p: Profile, eng: Engine): Profile {
        if (p.hostKeyPin.isNotEmpty()) return p
        val fingerprint = eng.hostKeyFingerprint()
        if (fingerprint.isEmpty()) {
            throw IOException("SSH host key fingerprint unavailable after connect")
        }
        // TOFU: trust this first accepted host key only after Prepare succeeds.
        // Merge into the latest generation instead of replacing the profile
        // from this potentially stale pre-Prepare snapshot.
        return ProfilesStore.mergeHostKeyPin(
            applicationContext, p.id, p.generation, fingerprint,
        ).fold(
            onSuccess = { pinned ->
                Mobile.addLog("app: pinned SSH host key $fingerprint for profile ${p.displayName}")
                pinned
            },
            onFailure = { throw it },
        )
    }

    /** Registration status is peer-only; it never starts VPN teardown/retry. */
    private suspend fun handlePeerUpdate(
        owner: Engine,
        callbackProfile: Profile,
        generation: Long,
        address: String,
        errorMessage: String,
    ) {
        val callback = PeerCallbackIdentity(owner, callbackProfile.id, generation)
        transitionMutex.withLock {
            if (!isCurrentPeerCallback(currentPeerIdentity(), callback)) return
            if (errorMessage.isNotEmpty() || address.isEmpty()) {
                val reason = peerErrorGuidance(
                    errorMessage.ifEmpty { "Peer registration returned no address" },
                )
                val resettable = resettablePeerError(errorMessage)
                peerAddress = null
                peerError = reason
                VpnController.update(
                    applyPeerStatus(
                        VpnController.state.value, currentPeerIdentity(), callback, "", reason, resettable,
                    ),
                )
                Mobile.addLog("app: peer registration failed: $reason")
                return
            }
        }

        // Do not display an in-memory-only lease. The merge is atomic and the
        // generation check prevents a slow callback from overwriting an edit.
        val saved = ProfilesStore.mergePreferredPeerAddress(
            applicationContext, callbackProfile.id, callbackProfile.generation, address,
        )
        transitionMutex.withLock {
            if (!isCurrentPeerCallback(currentPeerIdentity(), callback)) return
            saved.fold(
                onSuccess = { assigned ->
                    profile = assigned
                    peerAddress = address
                    peerError = null
                    VpnController.update(
                        applyPeerStatus(
                            VpnController.state.value, currentPeerIdentity(), callback, address, "",
                        ),
                    )
                    Mobile.addLog("app: local peer address: $address")
                },
                onFailure = { error ->
                    val reason = "Could not save local peer address: ${error.message ?: error}"
                    peerAddress = null
                    peerError = reason
                    VpnController.update(
                        applyPeerStatus(
                            VpnController.state.value, currentPeerIdentity(), callback, "", reason,
                        ),
                    )
                    Mobile.addLog("app: $reason")
                },
            )
        }
    }

    /**
     * Stop a failed/cancelled cycle. The wrapper is closed only if Start was
     * never entered; a detached descriptor is exclusively owned and closed by
     * Go, including every Go error path.
     */
    private suspend fun cleanupFailedCycle(eng: Engine, fd: ParcelFileDescriptor?) {
        withContext(NonCancellable) {
            transitionMutex.withLock {
                // Idempotent: cancels the session context (aborts an in-flight
                // dial) and releases partially-prepared SSH/tunnel resources.
                if (engine === eng) engine = null
                stopEngine(eng)
                runCatching { fd?.close() }
            }
        }
    }

    /**
     * The engine reported tunnel death (since Task 6 N3 a single failed
     * tun.Write ends the session with "link closed"). Reconnect through
     * the same single loop — unless the user stopped it.
     */
    private suspend fun handleDisconnect(
        owner: Engine,
        disconnectedProfile: Profile,
        generation: Long,
        reason: String,
    ) {
        // Ignore a late Done event from an engine superseded by Connect,
        // Disconnect, Revoke, or a failed attempt. Check before tracking this
        // coroutine so a stale callback cannot replace the current connectJob.
        val p = transitionMutex.withLock {
            if (engine !== owner || !isCurrentCycle(disconnectedProfile, generation)) {
                return@withLock null
            }
            connectJob = currentCoroutineContext()[Job]
            val current = profile ?: return@withLock null
            teardown()
            if (!isCurrentCycle(current, generation)) return@withLock null
            if (reason == REASON_STOPPED) return@withLock null // user-initiated Stop — no reconnect
            current
        } ?: return
        // Do not hold the transition lock through retries: a later command must
        // be able to cancel this job and supersede its generation.
        connectWithRetry(p, generation, resumed = true)
    }

    /**
     * The engine reported that name resolution through the tunnel stopped or
     * resumed working. The first failure of an outage reconnects once through
     * the same path as a dropped tunnel. Later failures keep the session and
     * show a warning, so the user sees that the connection is not usable.
     */
    private suspend fun handleConnectivity(
        owner: Engine,
        reportedProfile: Profile,
        generation: Long,
        healthy: Boolean,
    ) {
        var reconnectProfile: Profile? = null
        transitionMutex.withLock {
            if (engine !== owner || !isCurrentCycle(reportedProfile, generation)) return@withLock
            when (connectivityAction(connectivityReconnected, healthy)) {
                ConnectivityAction.IGNORE -> Unit
                ConnectivityAction.RECONNECT -> {
                    val current = profile ?: return@withLock
                    connectivityReconnected = true
                    Mobile.addLog("app: tunnel connectivity check failed; reconnecting")
                    // Same handoff as a tunnel drop: this coroutine becomes the
                    // connect job, so a later command can cancel it.
                    connectJob = currentCoroutineContext()[Job]
                    teardown()
                    if (isCurrentCycle(current, generation)) reconnectProfile = current
                }
                ConnectivityAction.WARN -> {
                    Mobile.addLog("app: $CONNECTIVITY_WARNING")
                    VpnController.update(
                        applyConnectivityWarning(
                            VpnController.state.value, getString(R.string.connectivity_warning),
                        ),
                    )
                }
                ConnectivityAction.RECOVERED -> {
                    connectivityReconnected = false
                    Mobile.addLog("app: tunnel connectivity recovered")
                    VpnController.update(applyConnectivityWarning(VpnController.state.value, null))
                }
            }
        }
        // Not under the transition lock: a later command must be able to
        // cancel this job and supersede its generation.
        reconnectProfile?.let { connectWithRetry(it, generation, resumed = true) }
    }

    private suspend fun stopEngine(target: Engine?) {
        if (target == null) return
        withContext(NonCancellable + Dispatchers.IO) {
            runCatching { target.stop() }
                .onFailure { Mobile.addLog("app: stop failed: ${it.message}") }
        }
    }

    /** Stop the active engine. Go exclusively owns and closes a detached fd. */
    private suspend fun teardown() {
        val old = engine
        engine = null
        stopEngine(old)
    }

    private fun mobileConfig(p: Profile): MobileConfig = MobileConfig().apply {
        setAddr(p.addr)
        setUser(p.user)
        setPassword(p.password)
        setKeyfile(p.keyfilePath)
        setHostKeyPin(p.hostKeyPin)
        setMode(p.mode)
        setPac(p.pac)
        setPort(p.port)
        setStack(p.stack)
        setInstallServer(p.installServer)
        setPeerSharing(p.peerSharing)
        setClientID(p.id)
        setDisplayName(p.displayName)
        setPreferredAddress(if (p.peerSharing) p.preferredPeerAddress else "")
        // Compatibility reporting needs the full versionName (including any
        // "+build" suffix); auto-install takes its release tag, or "latest"
        // when the versionName is not a release tag.
        setAppVersion(BuildConfig.VERSION_NAME)
        setVersion(autoInstallReleaseTag(BuildConfig.VERSION_NAME))
        // Same value the Builder got: the gVisor link MTU must match the
        // system interface MTU.
        setMTU(MTU)
    }

    internal fun humanReason(e: Exception): String {
        val msg = e.message ?: e.toString()
        return when {
            e is ProfileGenerationMismatchException ->
                "Profile changed while connecting; reconnect to use the latest settings"
            e is ProfileNotFoundException ->
                "Profile was deleted while connecting; reconnect with another saved profile"
            e is VpnPermissionDeniedException -> VPN_PERMISSION_DENIED_GUIDANCE
            isAuthFailure(msg) -> "Authentication failed — check the password or key"
            msg.contains("connect: connection refused", ignoreCase = true) ->
                "Server unreachable — is sship server running?"
            msg.contains("dial tcp", ignoreCase = true) ->
                "Cannot reach the SSH server — check address and network"
            else -> msg
        }
    }

    /**
     * The reason the user is shown for a failed connection. [humanReason]
     * stays English for the log lines; the VPN permission guidance is the one
     * reason that follows the phone's language.
     */
    internal fun displayReason(e: Exception): String =
        if (e is VpnPermissionDeniedException) {
            getString(R.string.vpn_consent_guidance)
        } else {
            humanReason(e)
        }

    private fun isAuthFailure(msg: String): Boolean =
        msg.contains("unable to authenticate", ignoreCase = true) ||
            msg.contains("authentication failed", ignoreCase = true) ||
            (msg.contains("ssh: handshake", ignoreCase = true) &&
                (msg.contains("password", ignoreCase = true) ||
                    msg.contains("publickey", ignoreCase = true)))

    // Permanent authentication, consent, and local configuration failures do
    // not self-heal. Transient network/tunnel failures are retried with
    // backoff: without an attempt limit for a reconnect, and with the five
    // attempt limit only for a first connection.
    internal fun isRetriable(e: Exception): Boolean {
        // The merge failed against an edited/deleted store generation. Retrying
        // would reuse this cycle's unchanged stale snapshot and can never heal.
        if (e is ProfileGenerationMismatchException || e is ProfileNotFoundException) return false
        if (e is VpnPermissionDeniedException) return false
        val msg = e.message ?: return false
        if (isAuthFailure(msg)) return false
        val permanentMarkers = listOf(
            "connect: connection refused",
            "ssh config invalid",
            "cannot resolve SSH key file path",
            "cannot read SSH key file",
            "cannot parse SSH key file",
            "parse PAC ",
            "invalid mode ",
            "remote DNS is loopback-only",
            "host key changed",
            "no such host",
            "missing port in address",
            "too many colons in address",
        )
        return permanentMarkers.none { msg.contains(it, ignoreCase = true) }
    }

    /**
     * Whether another connection attempt may follow. A fresh connect is
     * bounded by [MAX_ATTEMPTS]; a reconnect after an established session is
     * not, because a network that is still down after sleep must be retried
     * until it is back or the user disconnects.
     */
    internal fun shouldAttemptConnect(resumed: Boolean, attempt: Int): Boolean =
        resumed || attempt <= MAX_ATTEMPTS

    /** The wait before the next attempt: double the last one, at most [MAX_BACKOFF_MS]. */
    internal fun nextConnectBackoff(currentBackoffMs: Long): Long =
        minOf(currentBackoffMs * 2, MAX_BACKOFF_MS)

    private class VpnPermissionDeniedException : IOException("VPN permission denied")

    private fun startAsForeground(text: String) {
        val n = buildNotification(text)
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(NOTIFICATION_ID, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        } else {
            startForeground(NOTIFICATION_ID, n)
        }
    }

    private fun notify(text: String) {
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        nm.notify(NOTIFICATION_ID, buildNotification(text))
    }

    // Not private so the unit test can check what a tap on the notification does.
    internal fun buildNotification(text: String): Notification {
        val stopIntent = PendingIntent.getService(
            this, 1,
            Intent(this, SshipVpnService::class.java).setAction(ACTION_DISCONNECT),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        // A tap on the notification opens the app. Without a content intent
        // the system ignores the tap, and only the Disconnect action worked.
        val openApp = PendingIntent.getActivity(
            this, 0,
            Intent(this, MainActivity::class.java).addFlags(
                Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP,
            ),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        return Notification.Builder(this, CHANNEL_ID)
            .setContentIntent(openApp)
            .setContentTitle("sship")
            .setContentText(text)
            .setSmallIcon(android.R.drawable.ic_lock_lock)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .addAction(Notification.Action.Builder(null, getString(R.string.disconnect), stopIntent).build())
            .build()
    }

    private fun createChannel() {
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        nm.createNotificationChannel(
            NotificationChannel(
                CHANNEL_ID, getString(R.string.notification_channel), NotificationManager.IMPORTANCE_LOW,
            )
        )
    }

    override fun onDestroy() {
        // Do not cancel the scope before scheduling its final cleanup: the
        // cleanup coroutine cancels the scope after teardown completes.
        connectJob?.cancel()
        scope.launch {
            withContext(NonCancellable) {
                transitionMutex.withLock {
                    connectGeneration++
                    profile = null
                    teardown()
                }
            }
            scope.cancel()
        }
        super.onDestroy()
    }

    override fun onRevoke() {
        scope.launch { disconnect() }
    }
}
