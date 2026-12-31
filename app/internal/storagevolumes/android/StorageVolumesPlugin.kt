package dev.mygo

import android.content.Context
import android.os.Build
import android.os.Environment
import android.os.storage.StorageManager
import android.os.storage.StorageVolume
import org.json.JSONArray
import org.json.JSONObject
import java.io.File

class StorageVolumesPlugin : MyGoPlugin {
    override fun call(method: String, args: JSONObject, reply: PluginReply) {
        when (method) {
            "list" -> reply.success(JSONObject().put("volumes", listVolumes()))
            else -> reply.failure(PluginFailure("NoMethod", method))
        }
    }

    private fun listVolumes(): JSONArray {
        val ctx = PluginHost.context
        val sm = ctx.getSystemService(Context.STORAGE_SERVICE) as? StorageManager ?: return JSONArray()
        val arr = JSONArray()
        for (vol in sm.storageVolumes) {
            val state = vol.state
            if (state != Environment.MEDIA_MOUNTED && state != Environment.MEDIA_MOUNTED_READ_ONLY) {
                continue
            }
            val path = volumePath(vol) ?: continue
            val item = JSONObject()
                .put("path", path)
                .put("label", vol.getDescription(ctx).orEmpty())
                .put("uuid", vol.uuid.orEmpty())
                .put("primary", vol.isPrimary)
                .put("removable", vol.isRemovable)
                .put("readOnly", state == Environment.MEDIA_MOUNTED_READ_ONLY)
            arr.put(item)
        }
        return arr
    }

    private fun volumePath(vol: StorageVolume): String? {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            val dir = vol.directory
            if (dir != null) return dir.absolutePath
        }
        if (vol.isPrimary) {
            @Suppress("DEPRECATION")
            return Environment.getExternalStorageDirectory().absolutePath
        }
        val uuid = vol.uuid
        if (!uuid.isNullOrEmpty()) {
            val candidate = File("/storage/$uuid")
            if (candidate.isDirectory) return candidate.absolutePath
        }
        return null
    }
}
