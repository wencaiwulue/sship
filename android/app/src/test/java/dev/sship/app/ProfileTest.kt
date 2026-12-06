package dev.sship.app

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class ProfileTest {
    @Test
    fun blankDisplayNameRoundTripsForConnectAndFallsBackToAddress() {
        val saved = Profile(id = "profile-id", name = "", addr = "example.test:22", user = "alice")

        val connectProfile = Profile.fromJson(JSONObject(saved.toJson().toString()))

        assertEquals(saved, connectProfile)
        assertEquals(saved.addr, connectProfile.displayName)
    }

    @Test
    fun peerSharingDefaultsToEnabledWithoutAPreferredAddress() {
        val profile = Profile(id = "profile-id", name = "Phone", addr = "example.test:22", user = "alice")

        assertTrue(profile.peerSharing)
        assertEquals("", profile.preferredPeerAddress)
    }

    @Test
    fun peerSharingFieldsRoundTrip() {
        val saved = Profile(
            id = "profile-id", name = "Phone", addr = "example.test:22", user = "alice",
            peerSharing = false, preferredPeerAddress = "198.18.0.42",
        )

        val loaded = Profile.fromJson(JSONObject(saved.toJson().toString()))

        assertEquals(saved, loaded)
        assertFalse(loaded.peerSharing)
        assertEquals("198.18.0.42", loaded.preferredPeerAddress)
    }

    @Test
    fun legacyProfileWithoutPeerFieldsUsesCompatibleDefaults() {
        val legacy = JSONObject(
            Profile(id = "profile-id", name = "Phone", addr = "example.test:22", user = "alice")
                .toJson().toString(),
        ).apply {
            remove("peerSharing")
            remove("preferredPeerAddress")
        }

        val loaded = Profile.fromJson(legacy)

        assertTrue(loaded.peerSharing)
        assertEquals("", loaded.preferredPeerAddress)
    }
}
