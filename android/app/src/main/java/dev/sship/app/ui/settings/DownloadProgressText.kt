package dev.sship.app.ui.settings

import android.content.Context
import dev.sship.app.R

/** The text shown on the update row while the update is downloading. */
fun downloadProgressText(context: Context, downloaded: Long, total: Long): String =
    if (total > 0) {
        val percent = (downloaded * 100 / total).coerceAtMost(100L)
        context.getString(R.string.download_progress_percent, percent)
    } else {
        context.getString(R.string.download_progress_bytes, sizeLabel(downloaded))
    }

/** A number of bytes in B, KB or MB, with one decimal for KB and MB. */
internal fun sizeLabel(bytes: Long): String = when {
    bytes >= 1L shl 20 -> String.format(java.util.Locale.ROOT, "%.1f MB", bytes.toDouble() / (1L shl 20))
    bytes >= 1L shl 10 -> String.format(java.util.Locale.ROOT, "%.1f KB", bytes.toDouble() / (1L shl 10))
    else -> "$bytes B"
}
