package io.github.abnormisdictum.maildaemon

import io.github.abnormisdictum.maildaemon.push.Payload
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class PayloadTest {
    @Test
    fun mail() {
        val p = Payload.parse(
            """{"v":1,"type":"mail","count":7,"messages":[{"id":"x","account":"Work","from":"Anna","subject":"Hi","important":true},{"id":"y","account":"Work","from":"Bo","subject":""}]}""".toByteArray(),
        )!!
        assertEquals(7, p.total)
        assertEquals(2, p.messages.size)
        assertTrue(p.messages[0].important)
        assertEquals("", p.messages[1].subject)
    }

    @Test
    fun test() {
        val p = Payload.parse("""{"v":1,"type":"test","text":"It works","extra":1}""".toByteArray())!!
        assertEquals("It works", p.text)
        assertEquals(0, p.total)
    }

    @Test
    fun rejectsUnknown() {
        assertNull(Payload.parse("""{"v":2,"type":"mail"}""".toByteArray()))
        assertNull(Payload.parse("""{"v":1,"type":"shell"}""".toByteArray()))
        assertNull(Payload.parse("not json".toByteArray()))
        assertNull(Payload.parse(ByteArray(0)))
    }
}
