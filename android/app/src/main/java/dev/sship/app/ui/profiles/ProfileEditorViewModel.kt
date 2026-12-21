package dev.sship.app.ui.profiles

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.ViewModel

/**
 * The save state of one profile editor. It lives in a ViewModel scoped to the
 * editor's navigation entry, so a save in progress and its failure message
 * outlive the composition across a screen rotation.
 *
 * [saving] and [committed] also guard the files imported in the session: a
 * composition that goes away while a save is in progress, or after it has
 * committed, must not discard them.
 */
class ProfileEditorViewModel : ViewModel() {
    /** A failed save. [reason] is the store's own text, when it has one. */
    data class SaveFailure(val id: Long, val reason: String?)

    private var nextFailureId = 0L

    var saving by mutableStateOf(false)
        private set

    var committed by mutableStateOf(false)
        private set

    /** Kept until the page has shown it, so it is also shown after a rotation. */
    var failure by mutableStateOf<SaveFailure?>(null)
        private set

    /** Starts a save. Returns false when one is already in progress. */
    fun beginSave(): Boolean {
        if (saving) return false
        saving = true
        return true
    }

    /** Records the outcome of the save started by [beginSave]. */
    fun finishSave(result: Result<Unit>) {
        saving = false
        if (result.isSuccess) {
            committed = true
        } else {
            val reason = result.exceptionOrNull()?.message?.takeIf { it.isNotBlank() }
            failure = SaveFailure(++nextFailureId, reason)
        }
    }

    /** Called once the failure has been shown. */
    fun failureShown() {
        failure = null
    }
}
