package io.github.abnormisdictum.maildaemon

import io.github.abnormisdictum.maildaemon.util.Format
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import java.time.LocalDate
import java.time.ZoneId
import java.util.Locale

class FormatTest {
    private val utc = ZoneId.of("UTC")

    @Test
    fun shortDate() {
        val today = LocalDate.of(2026, 12, 8)
        assertEquals("8 Dec", Format.shortDate("2026-12-08T09:30:00Z", utc, LocalDate.of(2026, 12, 9), Locale.UK))
        assertEquals("08/12/2025", Format.shortDate("2025-12-08T09:30:00.123456Z", utc, today, Locale.UK))
        assertEquals("09:30", Format.shortDate("2026-12-08T10:30:00+01:00", utc, today, Locale.UK))
        assertEquals("", Format.shortDate("not a date", utc, today, Locale.UK))
        assertEquals("", Format.shortDate(null, utc, today, Locale.UK))
    }

    @Test
    fun size() {
        assertEquals("512 B", Format.size(512))
        assertEquals("2 KB", Format.size(2048))
        assertEquals("1.5 MB", Format.size(1572864))
    }

    @Test
    fun quote() {
        assertEquals("> a\n>\n> b", Format.quote("a\n\nb\n"))
    }

    @Test
    fun safeFileName() {
        assertEquals("_etc_passwd", Format.safeFileName("/etc/passwd", "x"))
        assertEquals("x", Format.safeFileName("..", "x"))
        assertEquals("report.pdf", Format.safeFileName("report.pdf", "x"))
        assertEquals("a_b", Format.safeFileName("a\u0000b", "x"))
    }

    @Test
    fun serverUrl() {
        assertEquals("https://mail.example.com", Format.serverUrl("mail.example.com/", false))
        assertEquals("https://mail.example.com:8443/md", Format.serverUrl(" https://mail.example.com:8443/md ", false))
        assertNull(Format.serverUrl("http://10.0.0.2:8080", false))
        assertEquals("http://10.0.0.2:8080", Format.serverUrl("http://10.0.0.2:8080", true))
        assertNull(Format.serverUrl("ftp://example.com", true))
        assertNull(Format.serverUrl("https://user@example.com", false))
        assertNull(Format.serverUrl("https://example.com/?a=b", false))
        assertNull(Format.serverUrl("", false))
    }
}
