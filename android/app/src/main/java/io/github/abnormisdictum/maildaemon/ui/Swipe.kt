package io.github.abnormisdictum.maildaemon.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Star
import androidx.compose.material.icons.outlined.Archive
import androidx.compose.material.icons.outlined.Block
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.MarkEmailRead
import androidx.compose.material.icons.outlined.MarkEmailUnread
import androidx.compose.material.icons.outlined.Report
import androidx.compose.material.icons.outlined.StarBorder
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SwipeToDismissBox
import androidx.compose.material3.SwipeToDismissBoxValue
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.rememberSwipeToDismissBoxState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import io.github.abnormisdictum.maildaemon.data.MessageSummary

/** What swiping a message in the list can do. */
enum class SwipeAction(val key: String, val title: String) {
    None("none", "Nothing"),
    Read("read", "Mark as read or unread"),
    Star("star", "Star or remove the star"),
    Archive("archive", "Archive"),
    Junk("junk", "Move to junk"),
    Delete("delete", "Delete");

    /** The label on the coloured strip behind the message, which depends on the message. */
    fun label(m: MessageSummary): String = when (this) {
        Read -> if (m.seen) "Mark unread" else "Mark read"
        Star -> if (m.starred) "Remove star" else "Star"
        else -> title
    }

    fun icon(m: MessageSummary): ImageVector = when (this) {
        None -> Icons.Outlined.Block
        Read -> if (m.seen) Icons.Outlined.MarkEmailUnread else Icons.Outlined.MarkEmailRead
        Star -> if (m.starred) Icons.Outlined.StarBorder else Icons.Filled.Star
        Archive -> Icons.Outlined.Archive
        Junk -> Icons.Outlined.Report
        Delete -> Icons.Outlined.Delete
    }

    @Composable
    fun colors(): Pair<Color, Color> = when (this) {
        None, Read -> MaterialTheme.colorScheme.primary to MaterialTheme.colorScheme.onPrimary
        Star -> MailColors.star to Color(0xFF111111)
        Archive -> MaterialTheme.colorScheme.tertiary to MaterialTheme.colorScheme.onTertiary
        Junk -> MaterialTheme.colorScheme.secondary to MaterialTheme.colorScheme.onSecondary
        Delete -> MaterialTheme.colorScheme.error to MaterialTheme.colorScheme.onError
    }

    companion object {
        fun of(key: String, default: SwipeAction) = entries.firstOrNull { it.key == key } ?: default
    }
}

/** What swiping right and left does; the user picks both in Settings. */
data class SwipeSettings(val right: SwipeAction = SwipeAction.Read, val left: SwipeAction = SwipeAction.Archive)

/**
 * A message that can be swiped. The message always springs back; the action
 * changes the list itself (a removed message leaves, a read one turns light).
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SwipeRow(msg: MessageSummary, swipe: SwipeSettings, enabled: Boolean, onAction: (SwipeAction) -> Unit, content: @Composable () -> Unit) {
    val current by rememberUpdatedState(swipe)
    val act by rememberUpdatedState(onAction)
    val state = rememberSwipeToDismissBoxState(
        confirmValueChange = { value ->
            when (value) {
                SwipeToDismissBoxValue.StartToEnd -> act(current.right)
                SwipeToDismissBoxValue.EndToStart -> act(current.left)
                SwipeToDismissBoxValue.Settled -> {}
            }
            false
        },
    )
    SwipeToDismissBox(
        state,
        modifier = Modifier.testTag("swipe-${msg.id}"),
        enableDismissFromStartToEnd = enabled && swipe.right != SwipeAction.None,
        enableDismissFromEndToStart = enabled && swipe.left != SwipeAction.None,
        backgroundContent = {
            val direction = state.dismissDirection
            val action = when (direction) {
                SwipeToDismissBoxValue.StartToEnd -> swipe.right
                SwipeToDismissBoxValue.EndToStart -> swipe.left
                else -> null
            }
            if (action != null) {
                val (bg, fg) = action.colors()
                Box(Modifier.fillMaxSize().background(bg).padding(horizontal = 24.dp)) {
                    Row(
                        Modifier.align(if (direction == SwipeToDismissBoxValue.StartToEnd) Alignment.CenterStart else Alignment.CenterEnd),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Icon(action.icon(msg), contentDescription = null, tint = fg)
                        Text(action.label(msg), color = fg, style = MaterialTheme.typography.labelLarge)
                    }
                }
            }
        },
    ) {
        Box(Modifier.background(MaterialTheme.colorScheme.background)) { content() }
    }
}

/** Settings → Swipe actions. */
@Composable
fun SwipeSettingsCard(s: SwipeSettings, onChange: (SwipeSettings) -> Unit) {
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Text(
            "What swiping a message in the list does. Delete asks whether to delete in MailDaemon only or on the mail server too.",
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        SwipeChoice("Swipe right", s.right, "swipe-right-setting") { onChange(s.copy(right = it)) }
        SwipeChoice("Swipe left", s.left, "swipe-left-setting") { onChange(s.copy(left = it)) }
    }
}

@Composable
private fun SwipeChoice(label: String, value: SwipeAction, tag: String, onPick: (SwipeAction) -> Unit) {
    var open by remember { mutableStateOf(false) }
    Row(verticalAlignment = Alignment.CenterVertically) {
        Text(label, Modifier.weight(1f))
        Box {
            TextButton(onClick = { open = true }, modifier = Modifier.testTag(tag)) { Text(value.title) }
            DropdownMenu(open, { open = false }) {
                SwipeAction.entries.forEach { a ->
                    DropdownMenuItem(text = { Text(a.title) }, onClick = { open = false; onPick(a) })
                }
            }
        }
    }
}
