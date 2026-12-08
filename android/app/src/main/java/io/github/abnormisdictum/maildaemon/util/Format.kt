package io.github.abnormisdictum.maildaemon.util

import java.time.Instant
import java.time.LocalDate
import java.time.OffsetDateTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle
import java.util.Locale

/** Formatting shared by the screens, kept free of Android so it can be unit tested. */
object Format {
    fun parse(iso: String?): Instant? = try {
        if (iso.isNullOrBlank()) null else OffsetDateTime.parse(iso).toInstant()
    } catch (e: Exception) {
        null
    }

    /** A short date for lists: the time today, the day this year, else the date. */
    fun shortDate(iso: String?, zone: ZoneId = ZoneId.systemDefault(), today: LocalDate = LocalDate.now(zone), locale: Locale = Locale.getDefault()): String {
        val t = parse(iso)?.atZone(zone) ?: return ""
        val d = t.toLocalDate()
        return when {
            d == today -> t.format(DateTimeFormatter.ofLocalizedTime(FormatStyle.SHORT).withLocale(locale))
            d.year == today.year -> t.format(DateTimeFormatter.ofPattern("d MMM", locale))
            else -> t.format(DateTimeFormatter.ofLocalizedDate(FormatStyle.SHORT).withLocale(locale))
        }
    }

    fun longDate(iso: String?, zone: ZoneId = ZoneId.systemDefault(), locale: Locale = Locale.getDefault()): String {
        val t = parse(iso)?.atZone(zone) ?: return ""
        return t.format(DateTimeFormatter.ofLocalizedDateTime(FormatStyle.MEDIUM, FormatStyle.SHORT).withLocale(locale))
    }

    fun size(bytes: Long): String = when {
        bytes < 1024 -> "$bytes B"
        bytes < 1024 * 1024 -> "${(bytes + 512) / 1024} KB"
        else -> String.format(Locale.ROOT, "%.1f MB", bytes / 1048576.0)
    }

    /** The original text quoted for a reply. */
    fun quote(text: String): String = text.trimEnd().lines().joinToString("\n") { if (it.isEmpty()) ">" else "> $it" }

    /** A file name that is safe to create in the app's cache. */
    fun safeFileName(name: String, fallback: String): String {
        val cleaned = name.replace(Regex("[\\\\/:*?\"<>|\\x00-\\x1f]"), "_").trim().trimStart('.')
        return cleaned.take(120).ifBlank { fallback }
    }

    /** The server address as typed, made a URL; null if it is not one. */
    fun serverUrl(input: String, allowHttp: Boolean): String? {
        var s = input.trim().trimEnd('/')
        if (s.isEmpty()) return null
        if (!s.contains("://")) s = "https://$s"
        val uri = try {
            java.net.URI(s)
        } catch (e: Exception) {
            return null
        }
        val scheme = uri.scheme?.lowercase() ?: return null
        if (uri.host.isNullOrBlank() || uri.rawQuery != null || uri.rawFragment != null || uri.rawUserInfo != null) return null
        if (scheme != "https" && !(scheme == "http" && allowHttp)) return null
        return s
    }
}
