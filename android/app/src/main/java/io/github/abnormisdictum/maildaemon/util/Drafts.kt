package io.github.abnormisdictum.maildaemon.util

import io.github.abnormisdictum.maildaemon.data.Address
import io.github.abnormisdictum.maildaemon.data.MessageDetail

/** The fields of a message being written. */
data class Draft(
    val accountId: String = "",
    val to: String = "",
    val cc: String = "",
    val bcc: String = "",
    val subject: String = "",
    val body: String = "",
    val inReplyTo: String = "",
    val references: String = "",
)

/** Replies and forwards, as the web app writes them. */
object Drafts {
    private fun fmt(a: Address) = if (a.name.isBlank()) a.address else "\"${a.name.replace("\"", "")}\" <${a.address}>"

    fun reply(m: MessageDetail, all: Boolean, ownAddresses: Set<String>, date: String): Draft {
        val own = ownAddresses.map { it.lowercase() }.toSet()
        fun pick(f: String) = m.addresses(f).filter { it.address.isNotBlank() }
        val replyTo = pick("reply-to").ifEmpty { pick("from") }
        var to = replyTo
        var cc = emptyList<Address>()
        if (all) {
            to = (replyTo + pick("to")).filter { it.address.lowercase() !in own }
            cc = pick("cc").filter { it.address.lowercase() !in own }
        }
        val toKeys = to.map { it.address.lowercase() }.toSet()
        return Draft(
            accountId = m.accountId,
            to = to.distinctBy { it.address.lowercase() }.joinToString(", ") { fmt(it) },
            cc = cc.distinctBy { it.address.lowercase() }.filter { it.address.lowercase() !in toKeys }.joinToString(", ") { fmt(it) },
            subject = m.subject.trim().let { if (Regex("^re:", RegexOption.IGNORE_CASE).containsMatchIn(it)) it else "Re: $it" },
            body = "\n\nOn $date, ${m.fromName.ifBlank { m.fromAddress }} wrote:\n" + Format.quote(m.textBody),
            inReplyTo = m.messageId,
            references = listOf(m.references, m.messageId).filter { it.isNotBlank() }.joinToString(" "),
        )
    }

    fun forward(m: MessageDetail, date: String): Draft {
        val subj = m.subject.trim()
        val addrs = { f: String -> m.addresses(f).joinToString(", ") { fmt(it) } }
        return Draft(
            accountId = m.accountId,
            subject = if (Regex("^fwd?:", RegexOption.IGNORE_CASE).containsMatchIn(subj)) subj else "Fwd: $subj",
            body = "\n\n---------- Forwarded message ----------\n" +
                "From: ${addrs("from").ifBlank { m.fromAddress }}\n" +
                "Date: $date\nSubject: $subj\nTo: ${addrs("to")}\n\n${m.textBody}",
        )
    }
}
