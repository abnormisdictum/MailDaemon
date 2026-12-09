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
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.Send
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.abnormisdictum.maildaemon.data.Answer
import io.github.abnormisdictum.maildaemon.data.ApiException
import io.github.abnormisdictum.maildaemon.data.Proposal
import io.github.abnormisdictum.maildaemon.data.ask
import io.github.abnormisdictum.maildaemon.data.confirmProposal
import io.github.abnormisdictum.maildaemon.data.discardProposal
import io.github.abnormisdictum.maildaemon.util.Format
import kotlinx.coroutines.launch

private class Turn(val question: String) {
    var text by mutableStateOf("")
    var status by mutableStateOf("")
    var answer by mutableStateOf<Answer?>(null)
    var error by mutableStateOf<String?>(null)
    var proposalState by mutableStateOf("") // "", "working", "applied", "cancelled"
    var outcome by mutableStateOf("")
}

/** Where a question looks: all mail, an account or a folder, or one message. */
private data class Scope(val label: String, val accountId: String = "", val mailboxId: String = "", val messageId: String = "")

@Composable
fun AskScreen(m: AppModel, mail: MailModel, start: Screen.Ask) {
    val scope = rememberCoroutineScope()
    val turns = remember { mutableStateListOf<Turn>() }
    var question by rememberSaveable { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    val scopes = remember(mail.accounts, mail.mailboxes) {
        buildList {
            if (start.messageId.isNotEmpty()) add(Scope("This message", messageId = start.messageId))
            add(Scope("All mail"))
            for (a in mail.accounts) add(Scope(a.name.ifBlank { a.email }, accountId = a.id))
            mail.mailbox(start.mailboxId)?.let { b -> add(Scope(b.label + " (folder)", accountId = b.accountId, mailboxId = b.id)) }
        }
    }
    var chosen by remember { mutableStateOf(scopes.first()) }
    var scopeMenu by remember { mutableStateOf(false) }
    val list = rememberLazyListState()

    fun ask() {
        val q = question.trim()
        if (q.isEmpty() || busy) return
        question = ""
        val t = Turn(q)
        turns.add(t)
        busy = true
        scope.launch {
            try {
                t.answer = m.api.ask(q, chosen.accountId, chosen.mailboxId, chosen.messageId, { text, _ -> t.text = text }, { t.status = it })
                t.text = t.answer!!.text
            } catch (e: ApiException) {
                t.error = e.message
            } finally {
                busy = false
            }
        }
    }

    LaunchedEffect(turns.size, turns.lastOrNull()?.text) { if (turns.isNotEmpty()) list.animateScrollToItem(turns.size - 1) }

    Scaffold(topBar = { BackBar("Ask AI", onBack = { m.back() }) }) { pad ->
        Column(Modifier.padding(pad).fillMaxSize().imePadding()) {
            LazyColumn(Modifier.weight(1f), state = list, contentPadding = androidx.compose.foundation.layout.PaddingValues(16.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
                if (turns.isEmpty()) {
                    item {
                        Text(
                            "Ask about your mail, such as “What did Anna say about the invoice?” or “Tag all newsletters”. " +
                                "Changes to your mail are proposed first and only made when you apply them.",
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
                itemsIndexed(turns) { _, t -> TurnView(m, t) }
            }
            Box {
                TextButton(onClick = { scopeMenu = true }, modifier = Modifier.padding(horizontal = 8.dp)) { Text("Looking in: ${chosen.label}") }
                DropdownMenu(scopeMenu, { scopeMenu = false }) {
                    for (s in scopes) DropdownMenuItem(text = { Text(s.label) }, onClick = { chosen = s; scopeMenu = false })
                }
            }
            Row(Modifier.padding(start = 16.dp, end = 8.dp, bottom = 8.dp), verticalAlignment = Alignment.CenterVertically) {
                OutlinedTextField(
                    question, { question = it.take(2000) },
                    placeholder = { Text("Ask a question") },
                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Send),
                    keyboardActions = KeyboardActions(onSend = { ask() }),
                    maxLines = 4,
                    modifier = Modifier.weight(1f),
                )
                IconButton(onClick = { ask() }, enabled = !busy && question.isNotBlank()) {
                    if (busy) SmallSpinner() else Icon(Icons.AutoMirrored.Filled.Send, contentDescription = "Ask")
                }
            }
        }
    }
}

@Composable
private fun TurnView(m: AppModel, t: Turn) {
    val scope = rememberCoroutineScope()
    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Text(t.question, fontWeight = FontWeight.SemiBold)
        when {
            t.error != null -> ErrorText(t.error)
            t.text.isEmpty() && t.answer == null -> Row(verticalAlignment = Alignment.CenterVertically) {
                SmallSpinner()
                Text(t.status.ifBlank { "Thinking…" }, Modifier.padding(start = 8.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            else -> SelectionContainer { Text(t.text) }
        }
        val a = t.answer ?: return@Column
        if (a.note.isNotBlank()) Text(a.note, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        a.proposal?.let { p -> ProposalCard(p, t) { apply ->
            t.proposalState = "working"
            scope.launch {
                try {
                    if (apply) {
                        val r = m.api.confirmProposal(p.id)
                        t.outcome = r.outcome?.let { o -> "Done: ${o.changed} of ${o.matched} matching messages changed." + (o.errors?.firstOrNull()?.let { " $it" } ?: "") }
                            ?: r.rule?.let { "Rule “${it.name}” created." } ?: "Done."
                        t.proposalState = "applied"
                        m.mail?.refresh()
                    } else {
                        m.api.discardProposal(p.id)
                        t.proposalState = "cancelled"
                    }
                } catch (e: ApiException) {
                    t.proposalState = ""
                    t.outcome = e.message ?: ""
                }
            }
        } }
        if (a.sources.isNotEmpty()) {
            Text("Messages used", style = MaterialTheme.typography.labelMedium, modifier = Modifier.padding(top = 4.dp))
            a.sources.take(10).forEachIndexed { i, s ->
                Row(Modifier.fillMaxWidth().clickable { m.navigate(Screen.Message(s.id)) }.padding(vertical = 4.dp)) {
                    Text(
                        "[${if (s.ref > 0) s.ref else i + 1}] ${s.fromName.ifBlank { s.fromAddress }} — ${s.subject.ifBlank { "(no subject)" }}",
                        maxLines = 1, overflow = TextOverflow.Ellipsis, style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.primary, modifier = Modifier.weight(1f),
                    )
                    Text(Format.shortDate(s.date), style = MaterialTheme.typography.labelSmall, modifier = Modifier.padding(start = 8.dp))
                }
            }
        }
        if (a.search == "tools") {
            Text(
                "The assistant searched your mail itself (${a.toolCalls} ${if (a.toolCalls == 1) "search" else "searches"}).",
                style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.outline,
            )
        }
        if (a.model.isNotBlank()) Text(a.model, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.outline)
    }
}

@Composable
private fun ProposalCard(p: Proposal, t: Turn, decide: (Boolean) -> Unit) {
    Card(colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.secondaryContainer)) {
        Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Text(if (p.kind == "rule") "Proposed rule" else "Proposed change", style = MaterialTheme.typography.labelLarge)
            if (p.error.isNotBlank()) {
                ErrorText(p.error)
                return@Column
            }
            if (p.name.isNotBlank()) Text(p.name, fontWeight = FontWeight.SemiBold)
            Text(p.description)
            Text(
                "Matches ${p.matched} of ${p.scanned} messages checked" + if (p.applyToExisting) "; applies to existing mail." else ".",
                style = MaterialTheme.typography.bodySmall,
            )
            for (e in p.examples.take(5)) {
                Text("• ${e.from} — ${e.subject}", style = MaterialTheme.typography.bodySmall, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
            when (t.proposalState) {
                "applied", "cancelled" -> Text(if (t.proposalState == "cancelled") "Cancelled." else t.outcome, style = MaterialTheme.typography.bodyMedium)
                else -> {
                    if (t.outcome.isNotBlank()) ErrorText(t.outcome)
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
                        Button(onClick = { decide(true) }, enabled = t.proposalState != "working") { Text("Apply") }
                        OutlinedButton(onClick = { decide(false) }, enabled = t.proposalState != "working") { Text("Cancel") }
                        if (t.proposalState == "working") SmallSpinner()
                    }
                }
            }
        }
    }
}
