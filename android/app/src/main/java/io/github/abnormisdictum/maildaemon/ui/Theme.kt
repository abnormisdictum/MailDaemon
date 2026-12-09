package io.github.abnormisdictum.maildaemon.ui

import android.os.Build
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.ColorScheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.dynamicDarkColorScheme
import androidx.compose.material3.dynamicLightColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.lerp
import androidx.compose.ui.graphics.luminance
import androidx.compose.ui.platform.LocalContext

/** An accent colour the user can choose. */
data class Accent(val name: String, val color: Color)

/** Twenty common tones, in colour-wheel order. Blue is the default. */
val Accents = listOf(
    Accent("Blue", Color(0xFF2B5BB5)),
    Accent("Sky", Color(0xFF0288D1)),
    Accent("Cyan", Color(0xFF0097A7)),
    Accent("Teal", Color(0xFF00897B)),
    Accent("Green", Color(0xFF2E7D32)),
    Accent("Lime", Color(0xFF689F38)),
    Accent("Olive", Color(0xFF827717)),
    Accent("Gold", Color(0xFFC79100)),
    Accent("Amber", Color(0xFFFFA000)),
    Accent("Orange", Color(0xFFEF6C00)),
    Accent("Coral", Color(0xFFF4511E)),
    Accent("Red", Color(0xFFD32F2F)),
    Accent("Rose", Color(0xFFE91E63)),
    Accent("Pink", Color(0xFFEC407A)),
    Accent("Raspberry", Color(0xFFAD1457)),
    Accent("Purple", Color(0xFF8E24AA)),
    Accent("Violet", Color(0xFF5E35B1)),
    Accent("Indigo", Color(0xFF3949AB)),
    Accent("Brown", Color(0xFF6D4C41)),
    Accent("Slate", Color(0xFF546E7A)),
)

fun accentNamed(name: String): Accent = Accents.firstOrNull { it.name == name } ?: Accents[0]

/** The user's appearance choices. */
data class ThemeSettings(
    val mode: String = "system", // "system", "light" or "dark"
    val accent: String = "Blue",
    /** Android 12 and newer: take the colours from the wallpaper instead. */
    val wallpaper: Boolean = true,
)

/** Colours that carry meaning in the mail list, as in the web app. */
object MailColors {
    val star = Color(0xFFF2B01E)
    val important = Color(0xFFD9452B)
    val low = Color(0xFF8A8F98)
}

private fun onColor(c: Color) = if (c.luminance() > 0.4f) Color(0xFF111111) else Color.White

/** A Material colour scheme built around one accent colour. */
fun accentScheme(accent: Color, dark: Boolean): ColorScheme {
    val secondary = lerp(accent, Color(0xFF6B7280), 0.55f)
    val tertiary = lerp(accent, Color(0xFF8E24AA), 0.35f)
    return if (!dark) {
        lightColorScheme(
            primary = accent, onPrimary = onColor(accent),
            primaryContainer = lerp(accent, Color.White, 0.82f), onPrimaryContainer = lerp(accent, Color.Black, 0.6f),
            secondary = secondary, onSecondary = onColor(secondary),
            secondaryContainer = lerp(accent, Color.White, 0.86f), onSecondaryContainer = lerp(accent, Color.Black, 0.65f),
            tertiary = tertiary, onTertiary = onColor(tertiary),
            tertiaryContainer = lerp(tertiary, Color.White, 0.84f), onTertiaryContainer = lerp(tertiary, Color.Black, 0.6f),
            surfaceTint = accent,
        )
    } else {
        val primary = lerp(accent, Color.White, 0.45f)
        val sec = lerp(secondary, Color.White, 0.45f)
        val ter = lerp(tertiary, Color.White, 0.45f)
        darkColorScheme(
            primary = primary, onPrimary = lerp(accent, Color.Black, 0.7f),
            primaryContainer = lerp(accent, Color.Black, 0.55f), onPrimaryContainer = lerp(accent, Color.White, 0.8f),
            secondary = sec, onSecondary = lerp(secondary, Color.Black, 0.7f),
            secondaryContainer = lerp(accent, Color(0xFF1B1B1F), 0.7f), onSecondaryContainer = lerp(accent, Color.White, 0.82f),
            tertiary = ter, onTertiary = lerp(tertiary, Color.Black, 0.7f),
            tertiaryContainer = lerp(tertiary, Color.Black, 0.55f), onTertiaryContainer = lerp(tertiary, Color.White, 0.8f),
            surfaceTint = primary,
        )
    }
}

/** Whether the app is dark with these settings. */
@Composable
fun isDark(t: ThemeSettings): Boolean = when (t.mode) {
    "light" -> false
    "dark" -> true
    else -> isSystemInDarkTheme()
}

@Composable
fun MailDaemonTheme(settings: ThemeSettings = ThemeSettings(), content: @Composable () -> Unit) {
    val dark = isDark(settings)
    val scheme = if (settings.wallpaper && Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
        val c = LocalContext.current
        if (dark) dynamicDarkColorScheme(c) else dynamicLightColorScheme(c)
    } else {
        accentScheme(accentNamed(settings.accent).color, dark)
    }
    MaterialTheme(colorScheme = scheme, content = content)
}
