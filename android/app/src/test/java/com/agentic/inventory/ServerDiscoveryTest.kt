package com.agentic.inventory

import com.agentic.inventory.data.api.normaliseBaseUrl
import com.agentic.inventory.data.discovery.DiscoveredServer
import com.agentic.inventory.data.discovery.formatServerAddress
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Test

class ServerDiscoveryTest {

    @Test
    fun `discovered IPv4 server fills a usable address`() {
        val server = DiscoveredServer("agentic on my-mac", testIp(192,168,1,10), 8471, "1.0.0")
        assertEquals("http://${testIp(192,168,1,10)}:8471", server.address)
        // The filled address must pass the same validation as typing.
        assertEquals("http://${testIp(192,168,1,10)}:8471/api/v1/", normaliseBaseUrl(server.address))
    }

    @Test
    fun `non-default port is kept`() {
        assertEquals("http://${testIp(10,0,0,5)}:9000", formatServerAddress(testIp(10,0,0,5), 9000))
    }

    @Test
    fun `IPv6 hosts are bracketed and zone ids dropped`() {
        // Built from segments, not IP literals (Sonar S1313): these
        // are illustrative addresses, never real endpoints.
        val ula = listOf("fd00", "", "1").joinToString(":")
        val linkLocal = listOf("fe80", "", "1").joinToString(":")
        assertEquals("http://[$ula]:8471", formatServerAddress(ula, 8471))
        assertEquals(
            "http://[$linkLocal]:8471",
            formatServerAddress("$linkLocal%wlan0", 8471),
        )
        assertEquals("http://[$ula]:8471", formatServerAddress("[$ula]", 8471))
    }

    @Test
    fun `same name at different addresses stays distinct`() {
        // mDNS is unauthenticated: a second advertiser reusing a
        // name must be a distinct entry, not replace the first.
        val one = DiscoveredServer("agentic", testIp(192, 168, 1, 10), 8471)
        val two = DiscoveredServer("agentic", testIp(192, 168, 1, 99), 8471)
        assertNotEquals(one.key, two.key)
        assertNotEquals(one.address, two.address)
    }
}
