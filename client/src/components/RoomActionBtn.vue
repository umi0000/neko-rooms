<template>
  <v-tooltip bottom v-if="tmpl" open-delay="300">
    <template v-slot:activator="{ on, attrs }">
      <v-btn v-bind="attrs" v-on="on" @click="Action" :aria-label="tmpl.tooltip" :color="tmpl.color" :disabled="disabled" :loading="loading"
        icon><v-icon>{{ tmpl.icon }}</v-icon></v-btn>
    </template>
    <span>{{ tmpl.tooltip }}</span>
  </v-tooltip>
</template>

<script lang="ts">
import { Vue, Component, Prop } from 'vue-property-decorator'
import { AxiosError } from 'axios'
import { RoomCopyOptions } from '@/api/index'

@Component
export default class RoomActionBtn extends Vue {
  @Prop(String) readonly action!: string
  @Prop(String) readonly roomId!: string
  @Prop(Boolean) readonly disabled!: boolean

  public loading = false

  get browserDataCopyEnabled(): boolean {
    return Boolean(this.$store.state.roomsConfig.browser_data_copy_enabled)
  }

  // eslint-disable-next-line
  get tmpl(): any | undefined {
    switch (this.action) {
      case 'start':
        return {
          dispatch: 'ROOMS_START',
          msg: 'Room started!',
          tooltip: 'Start',
          color: 'green',
          icon: 'mdi-play-circle-outline',
        }
      case 'stop':
        return {
          dispatch: 'ROOMS_STOP',
          msg: 'Room stopped!',
          tooltip: 'Stop',
          color: 'warning',
          icon: 'mdi-stop-circle-outline',
        }
      case 'pause':
        return {
          dispatch: 'ROOMS_PAUSE',
          msg: 'Room paused!',
          tooltip: 'Pause',
          color: 'orange',
          icon: 'mdi-pause-circle-outline',
        }
      case 'restart':
        return {
          dispatch: 'ROOMS_RESTART',
          msg: 'Room restarted!',
          tooltip: 'Restart',
          color: 'blue',
          icon: 'mdi-refresh',
        }
      case 'recreate':
        return {
          dispatch: 'ROOMS_RECREATE',
          msg: 'Room recreated!',
          tooltip: 'Recreate',
          color: 'blue',
          icon: 'mdi-cloud-refresh',
        }
      case 'copy':
        return {
          dispatch: 'ROOMS_COPY',
          msg: 'Room copied!',
          tooltip: 'Copy room',
          color: 'blue',
          icon: 'mdi-content-copy',
        }
      case 'remove':
        return {
          dispatch: 'ROOMS_REMOVE',
          msg: 'Room removed!',
          tooltip: 'Remove',
          color: 'red',
          icon: 'mdi-trash-can-outline',
        }
    }

    return undefined
  }

  async Action() {
    if (!this.tmpl) return

    let payload: string | { roomId: string; options: RoomCopyOptions } = this.roomId

    if (this.action === 'remove') {
      const { value } = await this.$swal({
        title: "Remove room",
        text: "Do you really want to remove this room?",
        icon: 'warning',
        showCancelButton: true,
        confirmButtonText: "Yes",
        cancelButtonText: "No",
      })

      if (!value) return
    } else if (this.action === 'recreate') {
      const { value } = await this.$swal({
        title: "Recreate room",
        text: "Do you really want to recreate this room? It will delete all your non-persistent data.",
        icon: 'warning',
        showCancelButton: true,
        confirmButtonText: "Yes",
        cancelButtonText: "No",
      })

      if (!value) return
    } else if (this.action === 'copy') {
      const { isConfirmed, value } = await this.$swal({
        title: 'Copy room',
        text: this.browserDataCopyEnabled
          ? 'The copy gets its own link and passwords. Custom environment variables and other data mounts are not copied. Inheriting browser data disconnects users from a running source room until it restarts. Saved website logins may not carry over.'
          : 'Only settings will be copied. Inheriting browser data requires room storage and authenticated admin access.',
        ...(this.browserDataCopyEnabled ? {
          input: 'checkbox' as const,
          inputValue: 0,
          inputPlaceholder: 'Inherit browser data',
        } : {}),
        showCancelButton: true,
        confirmButtonText: 'Copy and start',
      })

      if (!isConfirmed) return
      payload = {
        roomId: this.roomId,
        // eslint-disable-next-line
        options: { inherit_browser_data: Boolean(this.browserDataCopyEnabled && value) },
      }
    }

    this.loading = true

    try {
      await this.$store.dispatch(this.tmpl.dispatch, payload)
      this.$swal({
        title: this.tmpl.msg,
        icon: 'success',
      })
    } catch (e) {
      const response = (e as AxiosError).response
      if (response) {
        this.$swal({
          title: 'Server error',
          text: String(response.data),
          icon: 'error',
        })
      } else {
        this.$swal({
          title: 'Network error',
          text: String(e),
          icon: 'error',
        })
      }
    } finally {
      this.loading = false
    }
  }
}
</script>
