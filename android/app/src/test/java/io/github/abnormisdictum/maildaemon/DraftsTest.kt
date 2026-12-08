package io.github.abnormisdictum.maildaemon

import io.github.abnormisdictum.maildaemon.data.Address
import io.github.abnormisdictum.maildaemon.data.MessageDetail
import io.github.abnormisdictum.maildaemon.util.Drafts
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class DraftsTest {
    private val msg = MessageDetail(
        id = "m1",
        accountId = "a1",
        subject = "Lunch",
        fromName = "Anna",
        fromAddress = "anna@example.com",
        messageId = "<1@example.com>",
        references = "<0@example.com>",
        textBody = "Tuesday?\n",
        addresses = listOf(
            Address("from", "Anna", "anna@example.com"),
            Address("to", "Me", "me@example.com"),
            Address("to", "Bo", "bo@example.com"),
            Address("cc", "", "cy@example.com"),
            Address("cc", "", "ANNA@example.com"),
        ),
    )

    @Test
    fun reply() {
        val d = Drafts.reply(msg, all = false, ownAddresses = setOf("me@example.com"), date = "today")
        assertEquals("\"Anna\" <anna@example.com>", d.to)
        assertEquals("", d.cc)
        assertEquals("Re: Lunch", d.subject)
        assertEquals("<1@example.com>", d.inReplyTo)
        assertEquals("<0@example.com> <1@example.com>", d.references)
        assertTrue(d.body.endsWith("Anna wrote:\n> Tuesday?"))
    }

    @Test
    fun replyAllLeavesOutOwnAddresses() {
        val d = Drafts.reply(msg, all = true, ownAddresses = setOf("ME@example.com"), date = "today")
        assertEquals("\"Anna\" <anna@example.com>, \"Bo\" <bo@example.com>", d.to)
        assertEquals("cy@example.com", d.cc)
    }

    @Test
    fun replyToWins() {
        val m = msg.copy(addresses = msg.addresses.orEmpty() + Address("reply-to", "", "list@example.com"), subject = "RE: Lunch")
        val d = Drafts.reply(m, all = false, ownAddresses = emptySet(), date = "today")
        assertEquals("list@example.com", d.to)
        assertEquals("RE: Lunch", d.subject)
    }

    @Test
    fun forward() {
        val d = Drafts.forward(msg, "today")
        assertEquals("Fwd: Lunch", d.subject)
        assertEquals("", d.to)
        assertTrue(d.body.contains("From: \"Anna\" <anna@example.com>"))
        assertTrue(d.body.endsWith("Tuesday?\n"))
    }
}
