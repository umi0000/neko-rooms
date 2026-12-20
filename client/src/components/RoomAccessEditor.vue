<template>
  <div class="my-4">
    <h3 class="mb-1">Keycloak access</h3>
    <p>Select exact Keycloak usernames. Full group paths can be entered below; leave both lists empty to deny all Keycloak users.</p>
    <v-alert v-if="usersError" type="error" dense outlined class="mb-3">
      {{ usersError }}
    </v-alert>
    <v-row dense>
      <v-col cols="12" sm="6">
        <v-autocomplete
          v-model="userSelections"
          :items="userOptionsWithSelections"
          :item-text="userText"
          item-value="username"
          label="Room users"
          multiple
          chips
          small-chips
          deletable-chips
          outlined
          dense
          :loading="usersLoading"
          hide-details
          @input="update"
        />
        <v-textarea
          v-model="userGroups"
          label="Groups (optional, one per line)"
          placeholder="/teams/design"
          rows="2"
          outlined
          dense
          hide-details
          class="mt-2"
          autocomplete="off"
          spellcheck="false"
          @input="update"
        />
      </v-col>
      <v-col cols="12" sm="6">
        <v-autocomplete
          v-model="adminSelections"
          :items="adminOptions"
          :item-text="userText"
          item-value="username"
          label="Room admins"
          multiple
          chips
          small-chips
          deletable-chips
          outlined
          dense
          :loading="usersLoading"
          hide-details
          @input="update"
        />
        <v-textarea
          v-model="adminGroups"
          label="Groups (optional, one per line)"
          placeholder="/teams/leads"
          rows="2"
          outlined
          dense
          hide-details
          class="mt-2"
          autocomplete="off"
          spellcheck="false"
          @input="update"
        />
      </v-col>
    </v-row>
  </div>
</template>

<script lang="ts">
import { Vue, Component, Prop } from 'vue-property-decorator'
import { AxiosError } from 'axios'
import { Configuration, KeycloakApi, KeycloakUser, RoomAccess } from '@/api/index'
import { apiError } from '@/utils/apiError'

const keycloakApi = new KeycloakApi(new Configuration({
  basePath: (location.protocol + '//' + location.host + location.pathname).replace(/\/+$/, ''),
}))

@Component
export default class RoomAccessEditor extends Vue {
  @Prop(Object) readonly value!: RoomAccess

  userSelections: string[] = []
  adminSelections: string[] = []
  userGroups = ''
  adminGroups = ''
  userOptions: KeycloakUser[] = []
  usersLoading = false
  usersError = ''

  created() {
    this.syncValue(this.value)
    this.loadUsers()
  }

  syncValue(access: RoomAccess) {
    const users = access?.users || []
    const admins = access?.admins || []
    this.userSelections = users.filter(value => !value.startsWith('/'))
    this.adminSelections = admins.filter(value => !value.startsWith('/'))
    this.userGroups = users.filter(value => value.startsWith('/')).join('\n')
    this.adminGroups = admins.filter(value => value.startsWith('/')).join('\n')
  }

  async loadUsers() {
    this.usersLoading = true
    this.usersError = ''
    try {
      this.userOptions = (await keycloakApi.keycloakUsers()).data
    } catch (error) {
      const response = (error as AxiosError).response
      const responseData: unknown = response?.data
      const dataObject = responseData && typeof responseData === 'object'
        ? responseData as Record<string, unknown>
        : undefined
      const detailValue = typeof responseData === 'string'
        ? responseData
        : dataObject?.message || dataObject?.error || (responseData ? JSON.stringify(responseData) : apiError(error))
      const detail = String(detailValue)
      const unavailable = response?.status === 503 ? ' Keycloak user lookup is unavailable; check the service-account realm-management roles.' : ''
      this.usersError = `Unable to load Keycloak users.${unavailable} ${detail}`.trim()
    } finally {
      this.usersLoading = false
    }
  }

  get userOptionsWithSelections(): KeycloakUser[] {
    return this.optionsWithSelections(this.userSelections)
  }

  get adminOptions(): KeycloakUser[] {
    return this.optionsWithSelections(this.adminSelections)
  }

  optionsWithSelections(selections: string[]): KeycloakUser[] {
    const known = new Set(this.userOptions.map(user => user.username))
    const missing = selections
      .filter(username => !known.has(username))
      .map(username => ({ username, display_name: username }))
    return this.userOptions.concat(missing)
  }

  userText(user: KeycloakUser): string {
    if (!user.display_name || user.display_name === user.username) return user.username
    return `${user.display_name} (${user.username})`
  }

  groups(value: string): string[] {
    return value.split('\n').map(group => group.trim()).filter(Boolean)
  }

  update() {
    this.$emit('input', {
      users: this.userSelections.concat(this.groups(this.userGroups)),
      admins: this.adminSelections.concat(this.groups(this.adminGroups)),
    })
  }
}
</script>
