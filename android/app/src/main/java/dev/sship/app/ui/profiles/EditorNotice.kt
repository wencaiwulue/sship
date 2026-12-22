package dev.sship.app.ui.profiles

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue

/**
 * One message that must outlive the profile editor: a save that fails after
 * the user has left the editor has no page left to show its failure on, so
 * the message is kept here until the profiles list is shown.
 *
 * At most one notice is kept; a newer one replaces an older one that has not
 * been shown yet.
 */
object EditorNotice {
    /** [text] is resolved to the display language; a technical reason is part of it. */
    data class Notice(val text: String)

    /** The notice waiting to be shown, or null. Observed by the profiles list. */
    var pending: Notice? by mutableStateOf(null)
        private set

    fun set(text: String) {
        pending = Notice(text)
    }

    /** Takes the notice, so that it is shown once. */
    fun take(): Notice? = pending.also { pending = null }
}
