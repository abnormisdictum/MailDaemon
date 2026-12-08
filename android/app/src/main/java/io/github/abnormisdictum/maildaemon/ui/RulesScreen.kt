package io.github.abnormisdictum.maildaemon.ui

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.outlined.MoreVert
import androidx.compose.material3.Card
import androidx.compose.material3.Checkbox
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FloatingActionButton
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import io.github.abnormisdictum.maildaemon.data.ApiException
import io.github.abnormisdictum.maildaemon.data.Condition
import io.github.abnormisdictum.maildaemon.data.MailAction
import io.github.abnormisdictum.maildaemon.data.Rule
import io.github.abnormisdictum.maildaemon.data.RulePreview
import io.github.abnormisdictum.maildaemon.data.deleteRule
import io.github.abnormisdictum.maildaemon.data.previewRule
import io.github.abnormisdictum.maildaemon.data.rules
import io.github.abnormisdictum.maildaemon.data.runRule
import io.github.abnormisdictum.maildaemon.data.saveRule
import kotlinx.coroutines.launch

@Composable
fun RulesScreen(m: AppModel) {
    val scope = rememberCoroutineScope()
    var rules by remember { mutableStateOf<List<Rule>?>(null) }
    var error by remember { mutableStateOf<String?>(null) }
    var running by remember { mutableStateOf<Rule?>(null) }
    var deleting by remember { mutableStateOf<Rule?>(null) }

    suspend fun load() {
        try {
            rules = m.api.rules()
            error = null
        } catch (e: ApiException) {
            error = e.message
        }
    }
    LaunchedEffect(Unit) { load() }

    Scaffold(
        topBar = { BackBar("Rules", onBack = { m.back() }) },
        floatingActionButton = {
            FloatingActionButton(onClick = { m.navigate(Screen.RuleEdit(Rule(conditions = listOf(Condition()), actions = listOf(MailAction("tag", tags = emptyList()))))) }) {
                Icon(Icons.Filled.Add, contentDescription = "New rule")
            }
        },
    ) { pad ->
        val list = rules
        when {
            list == null && error != null -> Centered(error!!, Modifier.padding(pad))
            list == null -> Loading(Modifier.padding(pad))
            list.isEmpty() -> Centered("Rules sort new mail as it arrives: tag it, move it, star it and more. Add one with +.", Modifier.padding(pad))
            else -> LazyColumn(Modifier.padding(pad).fillMaxSize()) {
                items(list, key = { it.id }) { r ->
                    var menu by remember { mutableStateOf(false) }
                    Row(Modifier.fillMaxWidth().clickable { m.navigate(Screen.RuleEdit(r)) }.padding(start = 16.dp, top = 8.dp, bottom = 8.dp), verticalAlignment = Alignment.CenterVertically) {
                        Column(Modifier.weight(1f)) {
                            Text(r.name, fontWeight = FontWeight.SemiBold)
                            if (r.description.isNotBlank()) Text(r.description, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                            if (r.createdBy == "ai") Text("Created by the AI", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.tertiary)
                        }
                        Switch(r.enabled, { on ->
                            scope.launch {
                                try {
                                    m.api.saveRule(r.copy(enabled = on))
                                    load()
                                } catch (e: ApiException) {
                                    m.notice = e.message
                                }
                            }
                        })
                        Box {
                            IconButton(onClick = { menu = true }) { Icon(Icons.Outlined.MoreVert, contentDescription = "Rule actions") }
                            DropdownMenu(menu, { menu = false }) {
                                DropdownMenuItem(text = { Text("Run on existing mail…") }, onClick = { menu = false; running = r })
                                DropdownMenuItem(text = { Text("Delete") }, onClick = { menu = false; deleting = r })
                            }
                        }
                    }
                    HorizontalDivider()
                }
            }
        }
    }

    running?.let { r ->
        var preview by remember(r.id) { mutableStateOf<RulePreview?>(null) }
        LaunchedEffect(r.id) {
            try {
                preview = m.api.previewRule(r)
            } catch (e: ApiException) {
                running = null
                m.notice = e.message
            }
        }
        val p = preview
        ConfirmDialog(
            "Run “${r.name}”?",
            if (p == null) "Checking which messages match…" else "It matches ${p.matched} of the ${p.scanned} messages checked, and changes them now.",
            "Run",
            onDismiss = { running = null },
        ) {
            running = null
            scope.launch {
                try {
                    val o = m.api.runRule(r.id)
                    m.notice = "${o.changed} of ${o.matched} matching messages changed."
                    m.mail?.refresh()
                } catch (e: ApiException) {
                    m.notice = e.message
                }
            }
        }
    }
    deleting?.let { r ->
        ConfirmDialog("Delete “${r.name}”?", "Mail it already sorted stays as it is.", "Delete", onDismiss = { deleting = null }) {
            deleting = null
            scope.launch {
                try {
                    m.api.deleteRule(r.id)
                    load()
                } catch (e: ApiException) {
                    m.notice = e.message
                }
            }
        }
    }
}

private val fieldNames = linkedMapOf(
    "from" to "Sender", "to" to "Recipients", "subject" to "Subject", "body" to "Text", "any" to "Anywhere",
    "tag" to "Tag", "has_attachment" to "Has attachments", "starred" to "Starred", "importance" to "Importance",
    "folder" to "Folder", "size_kb" to "Size (KB)",
)
private val textOps = listOf("contains", "not_contains", "is", "is_not", "starts_with", "ends_with")
private val fieldOps = mapOf(
    "tag" to listOf("is", "is_not"), "has_attachment" to listOf("is"), "starred" to listOf("is"),
    "importance" to listOf("is"), "folder" to listOf("is", "is_not"), "size_kb" to listOf("greater", "less"),
)
private val opNames = mapOf(
    "contains" to "contains", "not_contains" to "does not contain", "is" to "is", "is_not" to "is not",
    "starts_with" to "starts with", "ends_with" to "ends with", "greater" to "is more than", "less" to "is less than",
)
private val actionNames = linkedMapOf(
    "tag" to "Add tags", "untag" to "Remove tags", "move" to "Move to folder", "star" to "Star", "unstar" to "Remove star",
    "importance" to "Set importance", "seen" to "Mark as read", "unseen" to "Mark as unread", "delete" to "Delete",
)

@Composable
private fun <T> Picker(value: T, options: List<T>, label: (T) -> String, modifier: Modifier = Modifier, onPick: (T) -> Unit) {
    var open by remember { mutableStateOf(false) }
    Box(modifier) {
        OutlinedButton(onClick = { open = true }) { Text(label(value), maxLines = 1) }
        DropdownMenu(open, { open = false }) {
            for (o in options) DropdownMenuItem(text = { Text(label(o)) }, onClick = { open = false; onPick(o) })
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun RuleEditScreen(m: AppModel, mail: MailModel, initial: Rule) {
    val scope = rememberCoroutineScope()
    var rule by remember(initial) { mutableStateOf(initial) }
    var error by remember { mutableStateOf<String?>(null) }
    var preview by remember { mutableStateOf<RulePreview?>(null) }
    var busy by remember { mutableStateOf(false) }
    val accountId = rule.accountId.orEmpty()
    val folders = if (accountId.isEmpty()) mail.mailboxes else mail.mailboxes.filter { it.accountId == accountId }
    fun folderLabel(id: String) = mail.mailbox(id)?.let { b -> (mail.account(b.accountId)?.name?.ifBlank { null }?.let { "$it / " } ?: "") + b.label } ?: "Choose a folder"

    Scaffold(topBar = {
        BackBar(if (rule.id.isEmpty()) "New rule" else "Edit rule", onBack = { m.back() }) {
            TextButton(enabled = !busy && rule.name.isNotBlank(), onClick = {
                busy = true
                scope.launch {
                    try {
                        m.api.saveRule(rule)
                        m.back()
                    } catch (e: ApiException) {
                        error = e.message
                    } finally {
                        busy = false
                    }
                }
            }) { Text("Save") }
        }
    }) { pad ->
        Column(Modifier.padding(pad).fillMaxSize().imePadding().verticalScroll(rememberScrollState()).padding(16.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            OutlinedTextField(rule.name, { rule = rule.copy(name = it.take(100)) }, label = { Text("Name") }, singleLine = true, modifier = Modifier.fillMaxWidth())
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text("For", Modifier.width(56.dp))
                Picker(accountId, listOf("") + mail.accounts.map { it.id }, { id -> if (id.isEmpty()) "Every account" else mail.account(id)?.email ?: id }) {
                    rule = rule.copy(accountId = it)
                }
            }
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text("Enabled", Modifier.weight(1f))
                Switch(rule.enabled, { rule = rule.copy(enabled = it) })
            }

            Text("When a message matches", style = MaterialTheme.typography.titleSmall)
            SingleChoiceSegmentedButtonRow {
                SegmentedButton(rule.matchAll, { rule = rule.copy(matchAll = true) }, SegmentedButtonDefaults.itemShape(0, 2)) { Text("All conditions") }
                SegmentedButton(!rule.matchAll, { rule = rule.copy(matchAll = false) }, SegmentedButtonDefaults.itemShape(1, 2)) { Text("Any condition") }
            }
            rule.conditions.forEachIndexed { i, c ->
                Card {
                    Column(Modifier.padding(8.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            Picker(c.field, fieldNames.keys.toList(), { fieldNames[it] ?: it }, Modifier.weight(1f)) { f ->
                                val ops = fieldOps[f] ?: textOps
                                val value = when (f) {
                                    "has_attachment", "starred" -> "true"
                                    "importance" -> "1"
                                    else -> if (f in fieldOps) "" else c.value
                                }
                                rule = rule.copy(conditions = rule.conditions.toMutableList().also { it[i] = Condition(f, ops.first(), value) })
                            }
                            IconButton(onClick = { rule = rule.copy(conditions = rule.conditions.filterIndexed { j, _ -> j != i }) }, enabled = rule.conditions.size > 1) {
                                Icon(Icons.Filled.Close, contentDescription = "Remove condition")
                            }
                        }
                        val ops = fieldOps[c.field] ?: textOps
                        fun set(x: Condition) { rule = rule.copy(conditions = rule.conditions.toMutableList().also { it[i] = x }) }
                        if (ops.size > 1) Picker(c.op, ops, { opNames[it] ?: it }) { set(c.copy(op = it)) }
                        when (c.field) {
                            "has_attachment", "starred" -> Picker(c.value.ifEmpty { "true" }, listOf("true", "false"), { if (it == "true") "Yes" else "No" }) { set(c.copy(value = it)) }
                            "importance" -> Picker(c.value.ifEmpty { "1" }, listOf("1", "0", "-1"), { when (it) { "1" -> "High"; "-1" -> "Low"; else -> "Normal" } }) { set(c.copy(value = it)) }
                            "folder" -> Picker(c.value, folders.map { it.id }, { folderLabel(it) }) { set(c.copy(value = it)) }
                            else -> OutlinedTextField(c.value, { set(c.copy(value = it)) }, label = { Text("Value") }, singleLine = true, modifier = Modifier.fillMaxWidth())
                        }
                    }
                }
            }
            TextButton(onClick = { rule = rule.copy(conditions = rule.conditions + Condition()) }) { Text("Add a condition") }

            Text("Then", style = MaterialTheme.typography.titleSmall)
            rule.actions.forEachIndexed { i, a ->
                fun set(x: MailAction) { rule = rule.copy(actions = rule.actions.toMutableList().also { it[i] = x }) }
                Card {
                    Column(Modifier.padding(8.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            Picker(a.type, actionNames.keys.toList(), { actionNames[it] ?: it }, Modifier.weight(1f)) { t ->
                                set(
                                    when (t) {
                                        "tag", "untag" -> MailAction(t, tags = emptyList())
                                        "importance" -> MailAction(t, importance = 1)
                                        "delete" -> MailAction(t, fromServer = false)
                                        else -> MailAction(t)
                                    },
                                )
                            }
                            IconButton(onClick = { rule = rule.copy(actions = rule.actions.filterIndexed { j, _ -> j != i }) }, enabled = rule.actions.size > 1) {
                                Icon(Icons.Filled.Close, contentDescription = "Remove action")
                            }
                        }
                        when (a.type) {
                            "tag", "untag" -> OutlinedTextField(
                                a.tags.orEmpty().joinToString(", "),
                                { s -> set(a.copy(tags = s.split(',').map { it.trim().lowercase() }.filter { it.isNotEmpty() })) },
                                label = { Text("Tags, separated by commas") }, singleLine = true, modifier = Modifier.fillMaxWidth(),
                            )
                            "importance" -> Picker(a.importance ?: 0, listOf(1, 0, -1), { when (it) { 1 -> "High"; -1 -> "Low"; else -> "Normal" } }) { set(a.copy(importance = it)) }
                            "move" -> if (accountId.isEmpty()) {
                                Text("Choose an account above to move mail to one of its folders.", style = MaterialTheme.typography.bodySmall)
                            } else {
                                Picker(a.mailboxId.orEmpty(), folders.map { it.id }, { folderLabel(it) }) { set(a.copy(mailboxId = it)) }
                            }
                            "delete" -> Row(verticalAlignment = Alignment.CenterVertically) {
                                Checkbox(a.fromServer == true, { set(a.copy(fromServer = it)) })
                                Text("Also delete it on the mail server")
                            }
                        }
                    }
                }
            }
            TextButton(onClick = { rule = rule.copy(actions = rule.actions + MailAction("star")) }) { Text("Add an action") }
            Row(verticalAlignment = Alignment.CenterVertically) {
                Checkbox(rule.stop, { rule = rule.copy(stop = it) })
                Text("Stop here: later rules do not see matching mail")
            }
            ErrorText(error)
            OutlinedButton(enabled = !busy, onClick = {
                busy = true
                scope.launch {
                    try {
                        preview = m.api.previewRule(rule)
                        error = null
                    } catch (e: ApiException) {
                        error = e.message
                    } finally {
                        busy = false
                    }
                }
            }) { Text("Preview") }
            preview?.let { p ->
                Card {
                    Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        if (p.description.isNotBlank()) Text(p.description)
                        Text("Matches ${p.matched} of the ${p.scanned} most recent messages.", style = MaterialTheme.typography.bodySmall)
                        p.examples.take(5).forEach { Text("• ${it.from} — ${it.subject}", style = MaterialTheme.typography.bodySmall, maxLines = 1) }
                    }
                }
            }
        }
    }
}
