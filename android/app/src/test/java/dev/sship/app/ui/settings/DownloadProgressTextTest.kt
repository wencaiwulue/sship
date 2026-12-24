package dev.sship.app.ui.settings

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class DownloadProgressTextTest {

    private val context: Context = ApplicationProvider.getApplicationContext()

    @Test
    fun percentWhenTheSizeIsKnown() {
        assertEquals(
            "Downloading… 42%",
            downloadProgressText(context, downloaded = 3 * 1048576L + 150 * 1024L, total = 7 * 1048576L + 400 * 1024L),
        )
    }

    @Test
    fun sizeWhenTheSizeIsUnknown() {
        assertEquals("Downloading… 3.1 MB", downloadProgressText(context, 3 * 1048576L + 150 * 1024L, 0))
    }

    @Test
    fun unitsFollowTheSize() {
        assertEquals("Downloading… 512 B", downloadProgressText(context, 512, 0))
        assertEquals("Downloading… 1.5 KB", downloadProgressText(context, 1536, 0))
    }

    @Test
    fun neverAboveOneHundredPercent() {
        assertEquals("Downloading… 100%", downloadProgressText(context, 2 * 1048576L, 1048576L))
    }
}
