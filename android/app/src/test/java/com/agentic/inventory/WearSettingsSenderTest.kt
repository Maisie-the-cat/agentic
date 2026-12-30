package com.agentic.inventory

import com.agentic.inventory.data.wear.WearSettingsSender
import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * The Data Layer path/keys are a contract with the watch app
 * (WearDataLayer in android/wear); pin them so a rename on one
 * side cannot silently break phone -> watch settings delivery.
 */
class WearSettingsSenderTest {

    @Test
    fun `data layer contract is pinned`() {
        assertEquals("/agentic/settings", WearSettingsSender.PATH)
        assertEquals("server", WearSettingsSender.KEY_SERVER)
        assertEquals("token", WearSettingsSender.KEY_TOKEN)
        assertEquals("sent_at", WearSettingsSender.KEY_SENT_AT)
    }
}
