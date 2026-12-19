<template>
  <div>
    <v-data-table :headers="headers" :items="rooms" class="elevation-1" :loading="loading"
      loading-text="Loading... Please wait" :hide-default-footer="rooms.length <= 10">
      <template v-slot:[`item.url`]="{ item }">
        <v-tooltip v-if="!oidc || item.access" bottom open-delay="300">
          <template v-slot:activator="{ on, attrs }">
            <v-btn v-bind="attrs" v-on="on" @click="roomId = item.id; dialog = true" color="blue" small class="mr-2" aria-label="Room information">
              <v-icon small>mdi-information-outline</v-icon></v-btn>
          </template>
          <span>View more information</span>
        </v-tooltip>
        <span v-if="oidc && !item.access" class="text-caption">
          {{ item.copy_supported ? 'Legacy — copy to enable Keycloak' : 'Legacy — Keycloak unavailable' }}
        </span>
        <form v-else-if="oidc" class="d-inline" :action="`api/rooms/${item.id}/enter`" method="post" target="_blank" rel="noopener">
          <v-btn type="submit" :disabled="!item.running || item.paused" small title="Open as room admin">
            Open
          </v-btn>
        </form>
        <v-tooltip v-else bottom open-delay="300">
          <template v-slot:activator="{ on, attrs }">
            <v-btn v-bind="attrs" v-on="on" :disabled="!item.running" :href="item.url" target="_blank" small> <v-icon
                small>mdi-open-in-new</v-icon></v-btn>
          </template>
          <span>Link to deployment</span>
        </v-tooltip>
      </template>
      <template v-slot:[`item.neko_image`]="{ item }">
        <RoomActionBtn v-if="!oidc || item.access" action="recreate" :roomId="item.id" />
        <span class="ml-3">{{ item.neko_image }}</span>
        <v-tooltip bottom open-delay="300" v-if="item.is_outdated">
          <template v-slot:activator="{ on, attrs }">
            <v-icon v-bind="attrs" v-on="on" class="ml-2" color="warning">mdi-update</v-icon>
          </template>
          <div class="text-center">This image is outdated. <br> Recreate room to update it.</div>
        </v-tooltip>
      </template>
      <template v-slot:[`item.max_connections`]="{ item }">
        <span v-if="item.max_connections > 0">{{ item.max_connections }}</span>
        <i v-else>uses mux</i>
      </template>
      <template v-slot:[`item.status`]="{ item }">
        <v-chip :color="item.running ? (item.status.includes('unhealthy') ? 'warning' : 'green') : 'red'" dark small> {{
          item.status }} </v-chip>
      </template>
      <template v-slot:[`item.created`]="{ item }">
        {{ item.created | timeago }}
      </template>
      <template v-slot:[`item.actions`]="{ item }">
        <RoomActionBtn v-if="!oidc || item.access" action="start" :roomId="item.id" :disabled="item.running" />
        <RoomActionBtn action="stop" :roomId="item.id" :disabled="!item.running && !item.paused" />
        <RoomActionBtn action="pause" :roomId="item.id" :disabled="!item.running" />
        <RoomActionBtn v-if="!oidc || item.access" action="restart" :roomId="item.id" :disabled="!item.running" />
        <v-btn v-if="item.copy_supported" @click="openOptions(item, true)" aria-label="Copy room" title="Copy room" icon color="blue">
          <v-icon>mdi-content-copy</v-icon>
        </v-btn>
        <v-btn v-if="oidc && item.access" @click="openOptions(item, false)" text small color="primary">Access</v-btn>
      </template>
      <template v-slot:[`item.destroy`]="{ item }">
        <RoomActionBtn action="remove" :roomId="item.id" />
      </template>
    </v-data-table>

    <v-dialog v-model="optionsOpen" persistent max-width="560px">
      <RoomOptions v-if="optionsOpen" :room="selectedRoom" :copy="copy" @finished="optionsOpen = false" />
    </v-dialog>

    <v-dialog v-model="dialog" max-width="920px">
      <v-card>
        <v-card-title class="headline">
          Room information
        </v-card-title>
        <v-card-text>
          <RoomInfo v-if="dialog" :roomId="roomId" />
        </v-card-text>
        <v-card-actions>
          <v-spacer></v-spacer>
          <v-btn color="grey" text @click="dialog = false">
            Close
          </v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>
  </div>
</template>

<script lang="ts">
import { Vue, Component, Prop } from 'vue-property-decorator'
import RoomInfo from '@/components/RoomInfo.vue'
import RoomActionBtn from '@/components/RoomActionBtn.vue'
import RoomOptions from '@/components/RoomOptions.vue'
import { RoomEntry } from '@/api/index'

@Component({
  components: {
    RoomInfo,
    RoomActionBtn,
    RoomOptions,
  }
})
export default class RoomsList extends Vue {
  @Prop(Boolean) readonly loading!: boolean

  public dialog = false
  public roomId = ''
  public optionsOpen = false
  public selectedRoom: RoomEntry | null = null
  public copy = false

  get oidc(): boolean {
    return this.$store.state.roomsConfig.oidc_enabled
  }

  openOptions(room: RoomEntry, copy: boolean) {
    this.selectedRoom = room
    this.copy = copy
    this.optionsOpen = true
  }

  get headers() {
    return [
      {
        text: 'Deployment',
        value: 'url',
        sortable: false,
      },
      { text: 'Name', value: 'name' },
      // when using mux we don't have max connections
      ...(!this.$store.state.roomsConfig.uses_mux ? [
        { text: 'Max connections', value: 'max_connections' }
      ] : []),
      { text: 'Neko image', value: 'neko_image' },
      { text: 'Status', value: 'status' },
      { text: 'Created', value: 'created' },
      {
        text: 'Actions',
        value: 'actions',
        sortable: false,
      },
      {
        text: 'Destroy',
        value: 'destroy',
        align: 'end',
        sortable: false,
      },
    ]
  }

  get rooms() {
    return this.$store.state.rooms
  }
}
</script>
