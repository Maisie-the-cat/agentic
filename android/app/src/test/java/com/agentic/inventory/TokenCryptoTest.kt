package com.agentic.inventory

import com.agentic.inventory.data.repository.TokenCrypto
import javax.crypto.KeyGenerator
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Test

class TokenCryptoTest {

    private fun key() = KeyGenerator.getInstance("AES")
        .apply { init(256) }.generateKey()

    @Test
    fun `encrypt decrypt round-trips`() {
        val k = key()
        val payload = TokenCrypto.encrypt(k, "secret-token-123")
        assertEquals("secret-token-123", TokenCrypto.decrypt(k, payload))
        // Ciphertext must not contain the plaintext.
        assertFalse(String(payload, Charsets.ISO_8859_1).contains("secret-token"))
    }

    @Test
    fun `each encryption uses a fresh IV`() {
        val k = key()
        val a = TokenCrypto.encrypt(k, "same")
        val b = TokenCrypto.encrypt(k, "same")
        assertFalse(a.contentEquals(b))
        assertEquals("same", TokenCrypto.decrypt(k, a))
        assertEquals("same", TokenCrypto.decrypt(k, b))
    }

    @Test
    fun `tampered or wrong-key ciphertext is rejected`() {
        val payload = TokenCrypto.encrypt(key(), "secret")
        assertThrows(Exception::class.java) { TokenCrypto.decrypt(key(), payload) }
        val tampered = payload.copyOf()
        tampered[tampered.lastIndex] = (tampered[tampered.lastIndex] + 1).toByte()
        // Same key needed for tamper check: re-encrypt with a known key.
        val k = key()
        val p2 = TokenCrypto.encrypt(k, "secret")
        p2[p2.lastIndex] = (p2[p2.lastIndex] + 1).toByte()
        assertThrows(Exception::class.java) { TokenCrypto.decrypt(k, p2) }
    }
}
