<template>
  <v-card>
    <v-form v-model="valid" @submit.prevent="save">
      <v-card-title class="text-break">{{ copy ? 'Copy room' : 'Room access' }}: {{ room.name }}</v-card-title>
      <v-card-text>
        <template v-if="copy">
          <v-text-field v-model="name" label="New room name" :rules="[nameRule]" autocomplete="off"
            hint="Leave blank for a generated name." persistent-hint />
          <p class="mt-3 mb-1">The copy gets a new link{{ oidc ? '' : ' and new passwords' }}. Custom environment variables and other data mounts are not copied.</p>
          <p v-if="oidc">Permissions are not copied. Set access for the new room below.</p>
          <template v-if="browserDataCopyEnabled">
            <v-checkbox v-model="inheritBrowserData" :disabled="mustStop" label="Inherit browser data" hide-details />
            <p v-if="mustStop">Stop the legacy room first to migrate its Chromium profile.</p>
            <v-alert v-if="inheritBrowserData" type="warning" outlined dense class="mt-2">
              <span v-if="room.running">Users will be disconnected while the source room restarts.</span>
              The new room may contain private data and active website sessions. Some logins may not transfer.
            </v-alert>
          </template>
          <p v-else>Inheriting browser data requires room storage and authenticated admin access.</p>
        </template>
        <RoomAccessEditor v-if="oidc" v-model="access" />
        <v-alert v-if="error" type="error" dense>{{ error }}</v-alert>
      </v-card-text>
      <v-card-actions>
        <v-spacer />
        <v-btn text :disabled="saving" @click="$emit('finished')">Cancel</v-btn>
        <v-btn type="submit" color="primary" :disabled="!valid" :loading="saving">
          {{ copy ? 'Copy and start' : 'Save access' }}
        </v-btn>
      </v-card-actions>
    </v-form>
  </v-card>
</template>

<script lang="ts">
import { Vue, Component, Prop } from 'vue-property-decorator'
import { RoomAccess, RoomCopyOptions, RoomEntry } from '@/api/index'
import { apiError } from '@/utils/apiError'
import { roomNameRule } from '@/utils/roomName'
import RoomAccessEditor from './RoomAccessEditor.vue'

@Component({ components: { RoomAccessEditor } })
export default class RoomOptions extends Vue {
  @Prop(Object) readonly room!: RoomEntry
  @Prop(Boolean) readonly copy!: boolean

  valid = true
  saving = false
  error = ''
  name = ''
  nameRule = roomNameRule
  inheritBrowserData = false
  access: RoomAccess = { users: [], admins: [] }

  created() {
    if (!this.copy && this.room.access) this.access = this.room.access
  }

  get oidc(): boolean {
    return this.$store.state.roomsConfig.oidc_enabled
  }

  get browserDataCopyEnabled(): boolean {
    return this.$store.state.roomsConfig.browser_data_copy_enabled
  }

  get mustStop(): boolean {
    return this.oidc && !this.room.access && Boolean(this.room.running || this.room.paused)
  }

  async save() {
    if (!this.valid || this.saving) return
    this.saving = true
    this.error = ''
    try {
      const roomId = this.room.id
      if (this.copy) {
        const options: RoomCopyOptions = {
          name: this.name || undefined,
          access: this.oidc ? this.access : undefined,
          inherit_browser_data: this.inheritBrowserData,
        }
        await this.$store.dispatch('ROOMS_COPY', { roomId, options })
      } else {
        await this.$store.dispatch('ROOMS_ACCESS_SET', { roomId, access: this.access })
      }
      this.$emit('finished')
    } catch (e) {
      this.error = apiError(e)
    } finally {
      this.saving = false
    }
  }
}
</script>
