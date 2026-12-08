package dev.sship.app

import android.content.ActivityNotFoundException
import android.content.ClipData
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.provider.Settings
import androidx.core.content.FileProvider
import androidx.test.core.app.ApplicationProvider
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.File

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class AppUpdaterTest {
    private val context = ApplicationProvider.getApplicationContext<Context>()

    @Before
    fun resetFileProviderCache() {
        // FileProvider keeps the path strategy per authority in a static cache,
        // while Robolectric gives every test method its own cache directory. A
        // strategy built by an earlier test points at that test's directory, so
        // the provider would reject this test's APK as outside its roots.
        val cache = FileProvider::class.java.getDeclaredField("sCache")
        cache.isAccessible = true
        val strategies = cache.get(null)
        assertTrue("FileProvider cache layout changed: ${strategies?.javaClass?.name}", strategies is MutableMap<*, *>)
        (strategies as MutableMap<*, *>).clear()
    }

    @After
    fun tearDown() {
        File(context.cacheDir, "updates").deleteRecursively()
        File(context.cacheDir, "update.apk").delete()
    }

    @Test
    fun `signature mismatch is rejected`() {
        val apk = File(context.cacheDir, "update.apk").apply { writeBytes("apk".toByteArray()) }
        val expectedHash = sha256(apk.readBytes())
        val verifier = ApkVerifier(
            context,
            installedSignature = sha256("aaa".toByteArray()),
            signatureFor = { sha256("bbb".toByteArray()) },
        )
        assertThrows(SecurityException::class.java) { verifier.verify(apk, expectedHash) }
    }

    @Test
    fun `checksum mismatch is rejected even for a signed apk`() {
        val apk = File(context.cacheDir, "update.apk").apply { writeBytes("apk".toByteArray()) }
        val signature = sha256("aaa".toByteArray())
        val verifier = ApkVerifier(context, installedSignature = signature, signatureFor = { signature })

        assertThrows(SecurityException::class.java) { verifier.verify(apk, sha256("tampered".toByteArray())) }
    }

    @Test
    fun `matching checksum and signature is accepted`() {
        val apk = File(context.cacheDir, "update.apk").apply { writeBytes("apk".toByteArray()) }
        val signature = sha256("aaa".toByteArray())
        val verifier = ApkVerifier(context, installedSignature = signature, signatureFor = { signature })

        verifier.verify(apk, sha256(apk.readBytes()))
    }

    @Test
    fun `apk without a readable signature is rejected`() {
        val apk = File(context.cacheDir, "update.apk").apply { writeBytes("not really an apk".toByteArray()) }
        val verifier = ApkVerifier(context, installedSignature = sha256("aaa".toByteArray()))

        assertThrows(SecurityException::class.java) { verifier.verify(apk, sha256(apk.readBytes())) }
    }

    @Test
    fun `missing apk is rejected`() {
        val verifier = ApkVerifier(context, installedSignature = sha256("aaa".toByteArray()), signatureFor = { "unused" })
        val missing = File(context.cacheDir, "missing.apk")

        assertThrows(SecurityException::class.java) { verifier.verify(missing, sha256("aaa".toByteArray())) }
    }

    @Test
    fun `missing permission opens the system consent screen instead of installing`() {
        val launched = mutableListOf<Intent>()
        val updater = AppUpdater(context, canInstall = { false }, launch = { launched.add(it) })
        val apk = downloadedApk()

        val result = updater.install(apk.path)

        assertEquals(AppUpdater.InstallResult.PermissionRequired, result)
        val intent = launched.single()
        assertEquals(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, intent.action)
        assertEquals("package:${context.packageName}", intent.data.toString())
        assertTrue("consent must leave the download for the retry", apk.exists())
    }

    @Test
    fun `granted permission hands the apk to the system installer`() {
        val launched = mutableListOf<Intent>()
        val updater = AppUpdater(context, canInstall = { true }, launch = { launched.add(it) })
        val apk = downloadedApk()

        val result = updater.install(apk.path)

        assertEquals(AppUpdater.InstallResult.Started, result)
        val intent = launched.single()
        assertEquals(Intent.ACTION_VIEW, intent.action)
        assertEquals("application/vnd.android.package-archive", intent.type)
        // Narrow cache-path authority: only updates/ inside the app's cache is shared.
        assertEquals(Uri.parse("content://${context.packageName}.updates/updates/sship-update.apk"), intent.data)
        assertTrue(intent.flags and Intent.FLAG_GRANT_READ_URI_PERMISSION != 0)
        assertEquals(intent.data, intent.clipData?.getItemAt(0)?.uri)
        assertTrue(apk.exists())
    }

    @Test
    fun `a device without an installer keeps the downloaded apk`() {
        val updater = AppUpdater(
            context,
            canInstall = { true },
            launch = { throw ActivityNotFoundException("no package installer") },
        )
        val apk = downloadedApk()

        val result = updater.install(apk.path)

        assertTrue(result is AppUpdater.InstallResult.Unavailable)
        assertTrue(apk.exists())
    }

    @Test
    fun `discard removes a downloaded apk`() {
        val apk = downloadedApk()
        val updater = AppUpdater(context, canInstall = { true }, launch = {})

        updater.discard(apk.path)

        assertTrue(!apk.exists())
    }

    private fun downloadedApk(): File =
        File(context.cacheDir, "updates/sship-update.apk").apply {
            parentFile!!.mkdirs()
            writeBytes("apk".toByteArray())
        }
}
