package dev.sship.app.ui.profiles

import android.app.Application
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.AndroidViewModel
import dev.sship.app.ProfilesStore
import dev.sship.app.R

/**
 * The save state of one profile editor. It lives in a ViewModel scoped to the
 * editor's navigation entry, so a save in progress and its failure message
 * outlive the composition across a screen rotation.
 *
 * [saving] and [committed] also guard the files imported in the session: a
 * composition that goes away while a save is in progress, or after it has
 * committed, must not discard them. The editor hands those files over to this
 * ViewModel when it goes away while saving, so a save that then fails still
 * discards them (see [keepImportsForFailedSave]).
 */
class ProfileEditorViewModel(application: Application) : AndroidViewModel(application) {
    /** A failed save. [reason] is the store's own text, when it has one. */
    data class SaveFailure(val id: Long, val reason: String?)

    private var nextFailureId = 0L

    var saving by mutableStateOf(false)
        private set

    var committed by mutableStateOf(false)
        private set

    /**
     * The page's "saved, go back" action, set while the editor is composed
     * and cleared when it goes away. A save that finishes after the user has
     * left the editor completes without navigating again.
     */
    private var savedAction: (() -> Unit)? = null

    /**
     * Files imported in the session, kept only while a save the editor no
     * longer waits for is in progress. Only these paths are ever discarded
     * here; a path a saved profile references is never among them.
     */
    private var leftOverImports: List<String> = emptyList()

    /** The editor is shown; a save that succeeds from now on goes back. */
    fun setSavedAction(action: () -> Unit) {
        savedAction = action
        leftOverImports = emptyList()
    }

    /**
     * The editor was left while a save is in progress. The files it imported
     * in the session are kept here: they are discarded if that save fails
     * ([finishSave]), and left to the editor again if it is shown once more.
     */
    fun keepImportsForFailedSave(paths: Collection<String>) {
        leftOverImports = paths.filter { it.isNotEmpty() }.distinct()
    }

    /** The editor was left; a save that succeeds from now on only completes. */
    fun clearSavedAction() {
        savedAction = null
    }

    /** Kept until the page has shown it, so it is also shown after a rotation. */
    var failure by mutableStateOf<SaveFailure?>(null)
        private set

    /** Starts a save. Returns false when one is already in progress. */
    fun beginSave(): Boolean {
        if (saving) return false
        saving = true
        return true
    }

    /**
     * Records the outcome of the save started by [beginSave]. A success goes
     * back only while the editor is still shown ([setSavedAction] not cleared).
     * A failure while the editor is still shown keeps the imported files for
     * a retry; after the editor was left, it discards the files the editor
     * handed over ([keepImportsForFailedSave]).
     */
    fun finishSave(result: Result<Unit>) {
        saving = false
        if (result.isSuccess) {
            committed = true
            savedAction?.invoke()
        } else {
            val reason = result.exceptionOrNull()?.message?.takeIf { it.isNotBlank() }
            if (savedAction == null) {
                leftOverImports.forEach { ProfilesStore.discardImportedFile(getApplication(), it) }
                // The editor is gone, so its failure message would reach
                // nobody: the profiles list shows this one instead.
                val context = getApplication<Application>()
                EditorNotice.set(
                    reason?.let { context.getString(R.string.save_failed_reason, it) }
                        ?: context.getString(R.string.could_not_save_profile),
                )
            }
            leftOverImports = emptyList()
            failure = SaveFailure(++nextFailureId, reason)
        }
    }

    /** Called once the failure has been shown. */
    fun failureShown() {
        failure = null
    }
}
