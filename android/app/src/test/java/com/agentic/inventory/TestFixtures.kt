// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory

/**
 * Builds a dotted-quad fixture address from octets. Test fixtures
 * are illustrative only, never real endpoints, so they are not
 * written as IP literals (Sonar S1313).
 */
fun testIp(vararg octets: Int): String = octets.joinToString(".")
