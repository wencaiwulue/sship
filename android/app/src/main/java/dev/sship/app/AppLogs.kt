package dev.sship.app

import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.core.content.FileProvider
import dev.sship.mobile.Mobile
import java.io.File

internal const val LOG_DIRECTORY = "logs"

/** The app's private directory that holds the saved log files. */
internal fun logDirectory(context: Context): File = File(context.filesDir, LOG_DIRECTORY)

/**
 * Starts saving log lines to files. The engine takes the first directory it
 * is given and ignores later calls, so this is safe to call from every entry
 * point: the activity and the VPN service, which Android can start on its
 * own for an always-on VPN. Returns false when the files could not be set up;
 * logging then stays in memory only. A unit test has no Go library, so the
 * call fails there with a LinkageError.
 */
internal fun installLogFiles(context: Context): Boolean =
    try {
        Mobile.setLogDirectory(logDirectory(context).absolutePath)
        true
    } catch (e: Exception) {
        false
    } catch (e: LinkageError) {
        false
    }

/**
 * The saved log files as URIs the system share sheet may read. A path whose
 * file is gone is left out: rotation can delete the oldest file between the
 * listing and the share, and it must not become an attachment that cannot be
 * opened.
 */
/**
 * Asks the engine to write out the log lines it is holding. Returns at once.
 * Does nothing when the Go library is not available, which is the case in
 * unit tests that run without it.
 */
internal fun requestLogFlush() {
    try {
        Mobile.flushLogFiles()
    } catch (e: LinkageError) {
        // Logging stays in memory only.
    }
}

internal fun logFileUris(context: Context, paths: List<String>): List<Uri> =
    paths.filter { it.isNotBlank() }.mapNotNull { path ->
        val file = File(path)
        if (!file.isFile) return@mapNotNull null
        FileProvider.getUriForFile(context, "${context.packageName}.logs", file)
    }

internal fun shareLogFilesIntent(uris: List<Uri>): Intent =
    Intent(Intent.ACTION_SEND_MULTIPLE).apply {
        type = "text/plain"
        putExtra(Intent.EXTRA_SUBJECT, "sship logs")
        putParcelableArrayListExtra(Intent.EXTRA_STREAM, ArrayList(uris))
        addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
    }

/** Opens the system share sheet with every saved log file. */
internal fun shareLogFiles(context: Context) {
    val uris = logFileUris(context, Mobile.logFiles().split('\n'))
    if (uris.isEmpty()) return
    context.startActivity(
        Intent.createChooser(shareLogFilesIntent(uris), "Share sship logs"),
    )
}
