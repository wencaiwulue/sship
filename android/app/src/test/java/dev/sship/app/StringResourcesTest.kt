package dev.sship.app

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.w3c.dom.Element
import java.io.File
import javax.xml.parsers.DocumentBuilderFactory

/** Checks that the English and Chinese string files define the same keys. */
class StringResourcesTest {

    private val resDir = File("src/main/res")
    private val placeholder = Regex("%\\d+\\$[sd]")

    private fun strings(file: File): Map<String, String> {
        val document = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
        val nodes = document.getElementsByTagName("string")
        val result = mutableMapOf<String, String>()
        for (i in 0 until nodes.length) {
            val element = nodes.item(i) as Element
            assertTrue("duplicate key ${element.getAttribute("name")}", element.getAttribute("name") !in result)
            result[element.getAttribute("name")] = element.textContent
        }
        return result
    }

    @Test
    fun `english and chinese define the same keys`() {
        val english = strings(File(resDir, "values/strings.xml"))
        val chinese = strings(File(resDir, "values-zh/strings.xml"))
        assertEquals("keys missing from the Chinese file", emptySet<String>(), english.keys - chinese.keys)
        assertEquals("keys missing from the English file", emptySet<String>(), chinese.keys - english.keys)
        assertTrue("no strings defined", english.size > 50)
    }

    @Test
    fun `no string is empty or blank`() {
        for (file in listOf(File(resDir, "values/strings.xml"), File(resDir, "values-zh/strings.xml"))) {
            for ((key, value) in strings(file)) {
                assertTrue("$key is empty in ${file.parentFile.name}", value.isNotBlank())
            }
        }
    }

    @Test
    fun `the vpn notification and its two messages are translated`() {
        val english = strings(File(resDir, "values/strings.xml"))
        val chinese = strings(File(resDir, "values-zh/strings.xml"))
        val keys = listOf(
            "notification_channel", "notification_connecting", "notification_connecting_no_profile",
            "notification_connected", "notification_failed", "vpn_consent_guidance", "connectivity_warning",
        )
        for (key in keys) {
            assertTrue("$key missing from the English file", key in english)
            assertTrue("$key missing from the Chinese file", key in chinese)
        }
    }

    @Test
    fun `placeholders match in both languages`() {
        val english = strings(File(resDir, "values/strings.xml"))
        val chinese = strings(File(resDir, "values-zh/strings.xml"))
        for (key in english.keys) {
            val expected = placeholder.findAll(english.getValue(key)).map { it.value }.sorted().toList()
            val actual = placeholder.findAll(chinese.getValue(key)).map { it.value }.sorted().toList()
            assertEquals("placeholders of $key differ", expected, actual)
        }
    }
}
