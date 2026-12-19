<template>
  <div>
    <v-switch class="mt-0 pt-0" hide-details color="success" label="Allow Keycloak users to create rooms"
      :input-value="allowCreate" :loading="busy" :disabled="busy || allowCreate === null" @change="change" />
    <v-alert v-if="error" type="error" dense class="mt-2">
      {{ error }} <v-btn small text :disabled="busy" @click="change()">Reload permissions</v-btn>
    </v-alert>
  </div>
</template>

<script lang="ts">
import { Vue, Component } from 'vue-property-decorator'
import { AccessSettings } from '@/api/index'
import { apiError } from '@/utils/apiError'

@Component
export default class PortalAccess extends Vue {
  allowCreate: boolean | null = null
  busy = false
  error = ''

  mounted() {
    this.change()
  }

  async change(value?: boolean) {
    this.busy = true
    this.error = ''
    try {
      const settings: AccessSettings = value === undefined
        ? await this.$store.dispatch('ACCESS_GET')
        : await this.$store.dispatch('ACCESS_SET', { allow_create: value })
      this.allowCreate = settings.allow_create
    } catch (e) {
      this.allowCreate = null
      this.error = apiError(e)
    } finally {
      this.busy = false
    }
  }
}
</script>
