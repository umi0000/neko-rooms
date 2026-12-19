<template>
  <div class="my-4">
    <h3 class="mb-1">Keycloak access</h3>
    <p>Enter one exact username or full group path per line. Room admins can also enter. Leave both lists empty to deny all Keycloak users.</p>
    <v-row dense>
      <v-col cols="12" sm="6">
        <v-textarea v-model="users" label="Room users" placeholder="alice&#10;/teams/design" @input="update"
          rows="3" outlined dense hide-details autocomplete="off" spellcheck="false" />
      </v-col>
      <v-col cols="12" sm="6">
        <v-textarea v-model="admins" label="Room admins" placeholder="bob&#10;/teams/leads" @input="update"
          rows="3" outlined dense hide-details autocomplete="off" spellcheck="false" />
      </v-col>
    </v-row>
  </div>
</template>

<script lang="ts">
import { Vue, Component, Prop } from 'vue-property-decorator'
import { RoomAccess } from '@/api/index'

@Component
export default class RoomAccessEditor extends Vue {
  @Prop(Object) readonly value!: RoomAccess

  // Keep unfinished lines in the draft, never in the submitted access lists.
  users = ''
  admins = ''

  created() {
    this.users = (this.value.users || []).join('\n')
    this.admins = (this.value.admins || []).join('\n')
  }

  update() {
    this.$emit('input', {
      users: this.users.split('\n').map(v => v.trim()).filter(Boolean),
      admins: this.admins.split('\n').map(v => v.trim()).filter(Boolean),
    })
  }
}
</script>
