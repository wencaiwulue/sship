package dev.sship.app.ui.profiles

import android.content.Context
import android.net.Uri
import java.io.File
import java.io.IOException
import java.util.UUID
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

// importKeyFile, importPacFile and importDocument copy the three functions
// from ui/ProfilesScreen.kt with `internal` instead of `private`, so the
// full-page editor can reuse them while the old dialog editor still exists.

internal suspend fun importKeyFile(context: Context, uri: Uri): File =
    importDocument(context, uri, "keys", "key")

internal suspend fun importPacFile(context: Context, uri: Uri): File =
    importDocument(context, uri, "pac", "profile")

internal suspend fun importDocument(
    context: Context,
    uri: Uri,
    directory: String,
    prefix: String,
): File = withContext(Dispatchers.IO) {
    // The Go engine reads plain paths, so copy the SAF document into
    // app-private storage instead of retaining the content URI.
    val dest = File(context.filesDir, "$directory/${UUID.randomUUID()}_$prefix")
    var complete = false
    try {
        val parent = dest.parentFile ?: throw IOException("Cannot create private file storage")
        if (!parent.exists() && !parent.mkdirs()) throw IOException("Cannot create private file storage")
        val input = context.contentResolver.openInputStream(uri)
            ?: throw IOException("Cannot open selected document")
        input.use { source ->
            dest.outputStream().use { output -> source.copyTo(output) }
        }
        complete = true
        dest
    } finally {
        // Covers failed copies and cancellation while a provider is copying.
        if (!complete) dest.delete()
    }
}
