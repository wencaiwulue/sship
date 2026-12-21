package dev.sship.app.ui.common

/** Route names. They never change with the display language. */
object Routes {
    const val CONNECT = "connect"
    const val PROFILES = "profiles"
    const val LOGS = "logs"
    const val SETTINGS = "settings"
    const val PROFILE_EDITOR = "profile/{mode}/{id}"

    /**
     * Route of the profile editor. [id] must not be empty: a new profile gets
     * its id before the editor is opened.
     */
    fun profileEditor(mode: EditorMode, id: String): String =
        "profile/${mode.name.lowercase()}/${android.net.Uri.encode(id)}"
}

/** Whether the profile editor edits an existing profile or creates one. */
enum class EditorMode { NEW, EDIT }
