package io.github.abnormisdictum.maildaemon.ui

import android.os.Build
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Check
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.luminance
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp

/** Settings → Appearance: light, dark or system, and the accent colour. */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun AppearanceSettings(t: ThemeSettings, onChange: (ThemeSettings) -> Unit) {
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        Text("Theme", style = MaterialTheme.typography.bodyMedium)
        val modes = listOf("system" to "System", "light" to "Light", "dark" to "Dark")
        SingleChoiceSegmentedButtonRow {
            modes.forEachIndexed { i, (value, label) ->
                SegmentedButton(t.mode == value, { onChange(t.copy(mode = value)) }, SegmentedButtonDefaults.itemShape(i, modes.size)) { Text(label) }
            }
        }
        val dynamic = Build.VERSION.SDK_INT >= Build.VERSION_CODES.S
        if (dynamic) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f).padding(end = 12.dp)) {
                    Text("Colours from the wallpaper")
                    Text("Use the colours Android picks from your wallpaper instead of an accent colour.",
                        style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                Switch(t.wallpaper, { onChange(t.copy(wallpaper = it)) })
            }
        }
        Text("Accent colour", style = MaterialTheme.typography.bodyMedium)
        FlowRow(horizontalArrangement = Arrangement.spacedBy(10.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            for (a in Accents) {
                val chosen = a.name == t.accent && !(dynamic && t.wallpaper)
                Box(
                    Modifier.size(40.dp).clip(CircleShape).background(a.color)
                        .border(BorderStroke(if (chosen) 3.dp else 0.dp, MaterialTheme.colorScheme.onSurface), CircleShape)
                        .clickable(role = Role.RadioButton) { onChange(t.copy(accent = a.name, wallpaper = false)) }
                        .semantics { contentDescription = a.name; selected = chosen },
                    contentAlignment = Alignment.Center,
                ) {
                    if (chosen) Icon(Icons.Filled.Check, contentDescription = null, tint = if (a.color.luminance() > 0.4f) Color.Black else Color.White)
                }
            }
        }
        Text(
            if (dynamic && t.wallpaper) "Choosing an accent colour turns the wallpaper's colours off." else accentNamed(t.accent).name,
            style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}
