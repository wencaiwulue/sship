package dev.sship.app

import android.content.Context
import android.content.pm.PackageInfo
import android.content.pm.PackageManager
import android.os.Build
import java.io.File
import java.security.MessageDigest

/**
 * Checks a downloaded update APK before anything is handed to the system
 * installer. Both checks must pass:
 *  - the file's SHA-256 equals the digest published in the release metadata;
 *  - the APK is signed with the same certificate as the installed sship app,
 *    so a valid checksum alone cannot install a differently signed package.
 *
 * A failed check throws [SecurityException]; the caller then deletes the file
 * and leaves the installed app untouched.
 */
class ApkVerifier(
    private val context: Context,
    private val installedSignature: String,
    // Reads the signing-certificate SHA-256 of an APK. Injectable so tests do
    // not need a real signed archive; production uses PackageManager.
    private val signatureFor: (File) -> String = { apk -> apkSignature(context, apk) },
) {
    /** @throws SecurityException when the checksum or the signer does not match. */
    fun verify(apk: File, expectedHash: String) {
        if (!apk.isFile) {
            throw SecurityException("Update APK is missing")
        }
        if (!sha256(apk).equals(expectedHash, ignoreCase = true)) {
            throw SecurityException("Update APK does not match the release checksum")
        }
        val signature = try {
            signatureFor(apk)
        } catch (e: SecurityException) {
            throw e
        } catch (e: Exception) {
            throw SecurityException("Cannot read the update APK signature", e)
        }
        if (signature.isBlank() || !signature.equals(installedSignature, ignoreCase = true)) {
            throw SecurityException("Update APK is not signed with the sship certificate")
        }
    }

    companion object {
        /** Builds a verifier pinned to the certificate this app was installed with. */
        fun forInstalledApp(context: Context): ApkVerifier =
            ApkVerifier(context, installedSignature(context))
    }
}

internal fun sha256(bytes: ByteArray): String {
    val digest = MessageDigest.getInstance("SHA-256").digest(bytes)
    return digest.joinToString("") { "%02x".format(it) }
}

/** Streams the file: an APK is far too large to hash from one byte array. */
internal fun sha256(file: File): String {
    val digest = MessageDigest.getInstance("SHA-256")
    file.inputStream().use { input ->
        val buffer = ByteArray(64 * 1024)
        while (true) {
            val read = input.read(buffer)
            if (read < 0) break
            digest.update(buffer, 0, read)
        }
    }
    return digest.digest().joinToString("") { "%02x".format(it) }
}

/** SHA-256 of the certificate sship is currently installed with. */
internal fun installedSignature(context: Context): String {
    val flags = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
        PackageManager.GET_SIGNING_CERTIFICATES
    } else {
        @Suppress("DEPRECATION")
        PackageManager.GET_SIGNATURES
    }
    val info = context.packageManager.getPackageInfo(context.packageName, flags)
    return signingCertificate(info) ?: throw SecurityException("Cannot read the installed app signature")
}

/** SHA-256 of the signing certificate of the APK at [apk]. */
internal fun apkSignature(context: Context, apk: File): String {
    val flags = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
        PackageManager.GET_SIGNING_CERTIFICATES
    } else {
        @Suppress("DEPRECATION")
        PackageManager.GET_SIGNATURES
    }
    val info = context.packageManager.getPackageArchiveInfo(apk.path, flags)
        ?: throw SecurityException("Cannot read the update APK signature")
    return signingCertificate(info) ?: throw SecurityException("Update APK is unsigned")
}

private fun signingCertificate(info: PackageInfo): String? {
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
        return info.signingInfo?.apkContentsSigners?.firstOrNull()?.let { sha256(it.toByteArray()) }
    }
    @Suppress("DEPRECATION")
    return info.signatures?.firstOrNull()?.let { sha256(it.toByteArray()) }
}
