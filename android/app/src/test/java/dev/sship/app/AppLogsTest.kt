package dev.sship.app

import android.content.Intent
import android.net.Uri
import androidx.core.content.FileProvider
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.File

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class AppLogsTest {
    private val context = androidx.test.core.app.ApplicationProvider.getApplicationContext<android.content.Context>()

    @Test
    fun `log files live in a private directory of the app`() {
        assertEquals(File(context.filesDir, "logs"), logDirectory(context))
    }

    @Test
    fun `every saved log file becomes a shareable uri`() {
        val dir = logDirectory(context).apply { mkdirs() }
        val oldest = File(dir, "sship.log.2").apply { writeText("oldest") }
        val newest = File(dir, "sship.log").apply { writeText("newest") }
        try {
            val uris = logFileUris(context, listOf(oldest.absolutePath, "", newest.absolutePath))

            assertEquals(2, uris.size)
            for (uri in uris) {
                assertEquals("content", uri.scheme)
                assertTrue(uri.toString().startsWith("content://${context.packageName}.logs/"))
            }
            val intent = shareLogFilesIntent(uris)
            assertEquals(Intent.ACTION_SEND_MULTIPLE, intent.action)
            assertEquals(2, intent.getParcelableArrayListExtra<Uri>(Intent.EXTRA_STREAM)?.size)
            assertTrue(intent.flags and Intent.FLAG_GRANT_READ_URI_PERMISSION != 0)
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun `no log file means nothing to share`() {
        logDirectory(context).deleteRecursively()
        assertTrue(logFileUris(context, listOf("", " ")).isEmpty())
    }

    @Test
    fun `a file outside the logs directory cannot be shared`() {
        val other = File(context.filesDir, "other.txt").apply { writeText("private") }
        try {
            assertThrows(IllegalArgumentException::class.java) {
                FileProvider.getUriForFile(context, "${context.packageName}.logs", other)
            }
        } finally {
            other.delete()
        }
    }

    @Test
    fun `a path whose file is gone is left out`() {
        val dir = logDirectory(context).apply { mkdirs() }
        val missing = File(dir, "sship.log.2")
        try {
            assertTrue(logFileUris(context, listOf(missing.absolutePath)).isEmpty())
        } finally {
            dir.deleteRecursively()
        }
    }
}
