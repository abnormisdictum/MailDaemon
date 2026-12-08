package io.github.abnormisdictum.maildaemon.ui

import android.os.Build
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.dynamicDarkColorScheme
import androidx.compose.material3.dynamicLightColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext

private val Light = lightColorScheme(
    primary = Color(0xFF2B5BB5),
    secondary = Color(0xFF55627A),
    tertiary = Color(0xFF7A5590),
)

private val Dark = darkColorScheme(
    primary = Color(0xFFAFC6FF),
    secondary = Color(0xFFBDC7DC),
    tertiary = Color(0xFFE6BAF5),
)

/** Colors that carry meaning in the mail list, as in the web app. */
object MailColors {
    val star = Color(0xFFF2B01E)
    val important = Color(0xFFD9452B)
    val low = Color(0xFF8A8F98)
}

@Composable
fun MailDaemonTheme(content: @Composable () -> Unit) {
    val dark = isSystemInDarkTheme()
    val scheme = when {
        Build.VERSION.SDK_INT >= Build.VERSION_CODES.S -> {
            val c = LocalContext.current
            if (dark) dynamicDarkColorScheme(c) else dynamicLightColorScheme(c)
        }
        dark -> Dark
        else -> Light
    }
    MaterialTheme(colorScheme = scheme, content = content)
}
