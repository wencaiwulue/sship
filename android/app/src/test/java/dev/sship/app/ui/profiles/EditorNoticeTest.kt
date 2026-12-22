package dev.sship.app.ui.profiles

import android.app.Application
import androidx.test.core.app.ApplicationProvider
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

/**
 * The notice that reports a save failing after the editor was left. The list
 * page observes [EditorNotice.pending] and shows each notice once.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class EditorNoticeTest {
    private lateinit var context: Application

    @Before
    fun setUp() {
        context = ApplicationProvider.getApplicationContext()
        EditorNotice.take()
    }

    @Test
    fun setMakesANoticePendingAndTakeReturnsItOnce() {
        EditorNotice.set("could not save")

        assertEquals(EditorNotice.Notice("could not save"), EditorNotice.pending)
        assertEquals(EditorNotice.Notice("could not save"), EditorNotice.take())
        assertNull(EditorNotice.pending)
        assertNull("a second take must not show the notice again", EditorNotice.take())
    }

    @Test
    fun aNewNoticeReplacesOneThatWasNotTaken() {
        EditorNotice.set("first")

        EditorNotice.set("second")

        assertEquals(EditorNotice.Notice("second"), EditorNotice.take())
        assertNull(EditorNotice.pending)
    }

    @Test
    fun failedSaveAfterTheEditorWasLeftPutsTheStoreReasonOnTheNotice() {
        val viewModel = ProfileEditorViewModel(context)
        viewModel.beginSave()
        viewModel.clearSavedAction()

        viewModel.finishSave(Result.failure(IllegalStateException("disk full")))

        val expected = context.getString(dev.sship.app.R.string.save_failed_reason, "disk full")
        assertEquals(expected, EditorNotice.take()?.text)
        assertNull(EditorNotice.pending)
    }

    @Test
    fun failedSaveAfterTheEditorWasLeftWithoutAReasonUsesTheGenericText() {
        val viewModel = ProfileEditorViewModel(context)
        viewModel.beginSave()
        viewModel.clearSavedAction()

        viewModel.finishSave(Result.failure(IllegalStateException("")))

        assertEquals(context.getString(dev.sship.app.R.string.could_not_save_profile), EditorNotice.take()?.text)
    }

    @Test
    fun failedSaveWhileTheEditorIsShownPutsNoNotice() {
        val viewModel = ProfileEditorViewModel(context)
        viewModel.beginSave()
        viewModel.setSavedAction { }

        viewModel.finishSave(Result.failure(IllegalStateException("disk full")))

        assertNull("the editor shows this failure itself", EditorNotice.pending)
    }

    @Test
    fun successfulSavePutsNoNotice() {
        val viewModel = ProfileEditorViewModel(context)
        viewModel.beginSave()
        viewModel.clearSavedAction()

        viewModel.finishSave(Result.success(Unit))

        assertNull(EditorNotice.pending)
    }
}
