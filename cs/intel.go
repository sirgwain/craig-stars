package cs

import (
	"fmt"
	"log/slog"
	"slices"
)

const ReportAgeUnexplored = -1
const Unowned = 0

// Each player has intel about planet, fleets, and other map objects. The discoverer is used to update the player
// intel with knowledge about the universe.
type discoverer interface {
	discoverPlayer(player *Player)
	discoverPlayerScores(player *Player, hiddenYears int)
	discoverPlanet(rules *Rules, planet *Planet, penScanned, exactPop bool) error
	discoverPlanetWithoutStarbase(rules *Rules, planet *Planet) error
	clearPlanetOwnerIntel(planet *Planet) error
	discoverPlanetStarbase(planet *Planet) error
	discoverPlanetCargo(planet *Planet) error
	discoverPlanetScanner(planet *Planet) error
	discoverPlanetTerraformability(planetNum int) error
	discoverFleet(fleet *Fleet, discoverName bool)
	discoverFleetCargo(fleet *Fleet)
	discoverFleetScanner(fleet *Fleet)
	discoverMinefield(minefield *Minefield)
	discoverMineralPacket(rules *Rules, mineralPacket *MineralPacket, packetPlayer *Player, target *Planet)
	discoverMineralPacketScanner(mineralPacket *MineralPacket)
	discoverMineralPacketCargo(mineralPacket *MineralPacket)
	discoverSalvage(salvage *Salvage)
	discoverWormhole(wormhole *Wormhole)
	discoverWormholeLink(wormhole1, wormhole2 *Wormhole)
	forgetWormhole(num int)
	discoverMysteryTrader(minefield *MysteryTrader)
	discoverDesign(design *ShipDesign, discoverSlots bool)
}

type discover struct {
	log    *slog.Logger
	player *Player
}

// A discoverer of discoverers. This implements the discover interface and
// is used to support discovering for a player and all of their allies when scanning, invading, etc
type discovererWithAllies struct {
	playerDiscoverer discover
	allyDiscoverers  []discover
}

func newDiscoverer(log *slog.Logger, player *Player) discoverer {
	discoverLogger := log.With(slog.Int("Player", player.Num))
	return &discover{discoverLogger, player}
}

func newDiscovererWithAllies(log *slog.Logger, player *Player, players []*Player) discoverer {
	// find any players we share maps with
	mapSharePlayers := make([]discover, 0, len(players))
	for i, relation := range player.Relations {
		if i == player.Num-1 {
			continue
		}
		if relation.Relation == PlayerRelationFriend && relation.ShareMap {
			discoverLogger := log.With(slog.Int("Player", players[i].Num))
			mapSharePlayers = append(mapSharePlayers, discover{discoverLogger, players[i]})
		}
	}

	discoverLogger := log.With(slog.Int("Player", player.Num))
	return &discovererWithAllies{
		playerDiscoverer: discover{discoverLogger, player},
		allyDiscoverers:  mapSharePlayers,
	}
}

type PlayerIntel struct {
	Name           string `json:"name"`
	Num            int    `json:"num"`
	Color          string `json:"color"`
	Seen           bool   `json:"seen,omitempty"`
	RaceName       string `json:"raceName,omitempty"`
	RacePluralName string `json:"racePluralName,omitempty"`
}

type ScoreIntel struct {
	ScoreHistory []PlayerScore `json:"scoreHistory,omitzero"`
}

// create a new Fleet object by key
func newFleetIntel(playerNum int, num int) *Fleet {
	return &Fleet{
		MapObject: MapObject{
			Type:      MapObjectTypeFleet,
			PlayerNum: playerNum,
			Num:       num,
		},
	}
}

// create a new Wormhole object by key
func newWormholeIntel(num int) *Wormhole {
	return &Wormhole{
		MapObject: MapObject{
			Type: MapObjectTypeWormhole,
			Num:  num,
		},
	}
}

// create a new Salvage object by key
func newSalvageIntel(playerNum int, num int) *Salvage {
	return &Salvage{
		MapObject: MapObject{
			Type:      MapObjectTypeSalvage,
			PlayerNum: playerNum,
			Num:       num,
		},
	}
}

// create a new Minefield object by key
func newMinefieldIntel(playerNum int, num int) *Minefield {
	return &Minefield{
		MapObject: MapObject{
			Type:      MapObjectTypeMinefield,
			PlayerNum: playerNum,
			Num:       num,
		},
	}
}

// create a new MineralPacket object by key
func newMineralPacketIntel(playerNum int, num int) *MineralPacket {
	return &MineralPacket{
		MapObject: MapObject{
			Type:      MapObjectTypeMineralPacket,
			PlayerNum: playerNum,
			Num:       num,
		},
	}
}

// create a new MysteryTrader object by key
func newMysteryTraderIntel(num int) *MysteryTrader {
	return &MysteryTrader{
		MapObject: MapObject{
			Type: MapObjectTypeMysteryTrader,
			Num:  num,
		},
	}
}

// true if we haven't explored this planet
func (intel *Planet) Unexplored() bool {
	return intel.ReportAge == ReportAgeUnexplored
}

// true if we have explored this planet
func (intel *Planet) Explored() bool {
	return intel.ReportAge != ReportAgeUnexplored
}

// discover a planet and add it to the player's intel
func (d *discover) discoverPlanet(rules *Rules, planet *Planet, penScanned, exactPop bool) error {

	player := d.player
	var intel *Planet
	planetIndex := planet.Num - 1

	if planetIndex < 0 || planetIndex >= len(player.PlanetIntels) {
		return fmt.Errorf("player %s cannot discover planet %s, planetIndex %d out of range", player, planet, planetIndex)
	}

	intel = player.PlanetIntels[planetIndex]

	// everyone knows these about planets
	intel.Position = planet.Position
	intel.Name = planet.Name
	intel.Num = planet.Num

	// basic scanning a planet tells you who owns it and whether it has a starbase
	// but you don't get hab/pop unless you own it
	intel.PlayerNum = planet.PlayerNum
	intel.Spec.HasStarbase = planet.Spec.HasStarbase
	intel.Spec.HasStargate = planet.Spec.HasStargate
	intel.Spec.HasMassDriver = planet.Spec.HasMassDriver
	intel.Spec.DockCapacity = planet.Spec.DockCapacity
	intel.starbaseSeen = true

	ownedByPlayer := planet.PlayerNum != Unowned && player.Num == planet.PlayerNum

	if !penScanned && !ownedByPlayer {
		// Non-pen scanning only gives you basic info
		return nil
	}

	if !ownedByPlayer && intel.ReportAge == ReportAgeUnexplored {
		// let the player know we discovered a new planet
		messager.planetDiscovered(player, planet)
		d.log.Debug("player discovered planet", slog.Int("Planet", planet.Num))
	}

	intel.ReportAge = 0
	intel.Hab = planet.Hab
	intel.BaseHab = planet.BaseHab
	intel.MineralConcentration = planet.MineralConcentration
	intel.Homeworld = planet.Homeworld
	intel.Spec.Habitability = player.Race.GetPlanetHabitability(intel.Hab)

	// terraforming
	terraformer := NewTerraformer()
	intel.Spec.TerraformAmount = terraformer.GetTerraformAmount(intel.Hab, intel.BaseHab, player, player)
	intel.Spec.MinTerraformAmount = terraformer.GetMinTerraformAmount(intel.Hab, intel.BaseHab, player, player)
	intel.Spec.CanTerraform = intel.Spec.TerraformAmount.absSum() > 0
	intel.Spec.TerraformedHabitability = player.Race.GetPlanetHabitability(planet.Hab.Add(intel.Spec.TerraformAmount))
	intel.Spec.MaxPopulation = planet.getMaxPopulation(rules, player, intel.Spec.Habitability)

	// discover defense coverage
	intel.Spec.DefenseCoverage = planet.Spec.DefenseCoverage
	intel.Spec.DefenseCoverageSmart = planet.Spec.DefenseCoverageSmart

	// these should never be nil...
	if !ownedByPlayer && planet.Spec.HasStarbase && planet.Starbase != nil && planet.Starbase.Tokens[0].design != nil {
		design := planet.Starbase.Tokens[0].design
		intel.Spec.StarbaseDesignName = design.Name
		intel.Spec.StarbaseDesignNum = design.Num
		d.discoverDesign(design, false)
	}

	// players know their exact planet pops (as well as those of other players sharing map intel),
	// but foreign pop readings are slightly off
	if exactPop {
		intel.Cargo.Colonists = planet.Cargo.Colonists
	} else {
		// generate a random error within range [1-scanError, 1+scanError]
		randomPopulationError := rules.random.Float64()*(rules.PopulationScannerError*2) - rules.PopulationScannerError
		intel.Cargo.Colonists = int(max(0, float64(planet.Cargo.Colonists)*(1-randomPopulationError)))
	}

	return nil
}

// discover a pen scanned planet whose starbase is hidden from us by its cloak. The planet looks like it has no
// starbase, unless we (or an ally) already saw the starbase some other way this year
func (d *discover) discoverPlanetWithoutStarbase(rules *Rules, planet *Planet) error {
	intel := d.player.GetPlanetIntel(planet.Num)
	if intel == nil {
		return fmt.Errorf("player %s cannot discover planet %s, no intel for planet %d", d.player, planet, planet.Num)
	}

	starbaseSeen := intel.starbaseSeen
	starbaseSpec := PlanetStarbaseSpec{}
	if starbaseSeen {
		starbaseSpec = intel.Spec.PlanetStarbaseSpec
	}

	withoutStarbase := *planet
	withoutStarbase.Starbase = nil
	withoutStarbase.Spec.PlanetStarbaseSpec = PlanetStarbaseSpec{}
	if err := d.discoverPlanet(rules, &withoutStarbase, true, false); err != nil {
		return err
	}

	intel.starbaseSeen = starbaseSeen
	intel.Spec.PlanetStarbaseSpec = starbaseSpec
	return nil
}

// discover only the planet owner, but nothing else about a planet
func (d *discover) clearPlanetOwnerIntel(planet *Planet) error {

	player := d.player
	var intel *Planet
	planetIndex := planet.Num - 1

	if planetIndex < 0 || planetIndex >= len(player.PlanetIntels) {
		return fmt.Errorf("player %s cannot discover planet %s, planetIndex %d out of range", player, planet, planetIndex)
	}

	intel = player.PlanetIntels[planetIndex]

	// if we've been invaded, reset our planet knowledge as if it was
	// unowned, but we maintain knowledge of hab
	intel.PlayerNum = Unowned
	intel.Cargo.Colonists = 0
	intel.Spec.HasStarbase = false
	intel.Spec.HasStargate = false
	intel.Spec.DockCapacity = None
	intel.Spec.HasMassDriver = false
	intel.Spec.StarbaseDesignName = ""
	intel.Spec.StarbaseDesignNum = 0
	intel.ReportAge = 0

	d.log.Debug("player cleared planet owner intel", slog.Int("Planet", planet.Num))

	return nil
}

// discover a planet's starbase specs after a battle
func (d *discover) discoverPlanetStarbase(planet *Planet) error {
	player := d.player
	var intel *Planet
	planetIndex := planet.Num - 1

	if planetIndex < 0 || planetIndex >= len(player.PlanetIntels) {
		return fmt.Errorf("player %s cannot discover planet %s, planetIndex %d out of range", player, planet, planetIndex)
	}

	intel = player.PlanetIntels[planetIndex]

	intel.Spec.HasStarbase = planet.Spec.HasStarbase
	intel.Spec.HasStargate = planet.Spec.HasStargate
	intel.Spec.HasMassDriver = planet.Spec.HasMassDriver
	intel.Spec.DockCapacity = planet.Spec.DockCapacity

	intel.starbaseSeen = true

	// we fought this starbase (or watched it die), so we know which design is in orbit now
	if planet.Spec.HasStarbase && planet.Starbase != nil && planet.Starbase.Tokens[0].design != nil {
		design := planet.Starbase.Tokens[0].design
		intel.Spec.StarbaseDesignName = design.Name
		intel.Spec.StarbaseDesignNum = design.Num
	} else {
		intel.Spec.StarbaseDesignName = ""
		intel.Spec.StarbaseDesignNum = 0
	}

	return nil
}

// discover the cargo of a planet
func (d *discover) discoverPlanetCargo(planet *Planet) error {

	player := d.player
	var intel *Planet
	planetIndex := planet.Num - 1

	if planetIndex < 0 || planetIndex >= len(player.PlanetIntels) {
		return fmt.Errorf("player %s cannot discover planet %s, planetIndex %d out of range", player, planet, planetIndex)
	}

	intel = player.PlanetIntels[planetIndex]

	// only the minerals, the population reading comes from scanning the planet
	intel.Cargo.Ironium = planet.Cargo.Ironium
	intel.Cargo.Boranium = planet.Cargo.Boranium
	intel.Cargo.Germanium = planet.Cargo.Germanium

	return nil
}

func (d *discover) discoverPlanetScanner(planet *Planet) error {

	player := d.player
	var intel *Planet
	planetIndex := planet.Num - 1

	if planetIndex < 0 || planetIndex >= len(player.PlanetIntels) {
		return fmt.Errorf("player %s cannot discover planet %s, planetIndex %d out of range", player, planet, planetIndex)
	}

	intel = player.PlanetIntels[planetIndex]

	intel.Spec.Scanner = planet.Spec.Scanner
	intel.Spec.ScanRange = planet.Spec.ScanRange
	intel.Spec.ScanRangePen = planet.Spec.ScanRangePen

	return nil
}

func (d *discover) discoverPlanetTerraformability(planetNum int) error {
	player := d.player
	var intel *Planet
	planetIndex := planetNum - 1

	if planetIndex < 0 || planetIndex >= len(player.PlanetIntels) {
		return fmt.Errorf("planetIndex %d out of range", planetIndex)
	}

	intel = player.PlanetIntels[planetIndex]

	// if we've discovered this planet before, update the terraform stats
	if intel.ReportAge != ReportAgeUnexplored {
		// terraforming
		terraformer := NewTerraformer()
		intel.Spec.TerraformAmount = terraformer.GetTerraformAmount(intel.Hab, intel.BaseHab, player, player)
		intel.Spec.MinTerraformAmount = terraformer.GetMinTerraformAmount(intel.Hab, intel.BaseHab, player, player)
		intel.Spec.CanTerraform = intel.Spec.TerraformAmount.absSum() > 0
		intel.Spec.TerraformedHabitability = player.Race.GetPlanetHabitability(intel.Hab.Add(intel.Spec.TerraformAmount))
	}
	return nil
}

// discover a fleet and add it to the player's fleet intel
func (d *discover) discoverFleet(fleet *Fleet, discoverName bool) {
	player := d.player
	intel := player.GetFleetIntel(fleet.PlayerNum, fleet.Num)
	if intel == nil {
		// discover this new minefield
		intel = newFleetIntel(fleet.PlayerNum, fleet.Num)
		player.FleetIntels = append(player.FleetIntels, intel)
		intel = player.FleetIntels[len(player.FleetIntels)-1]
		d.log.Debug("player discovered fleet",
			slog.Int("FleetPlayer", fleet.PlayerNum),
			slog.Int("Fleet", fleet.Num))
	}

	intel.BaseName = fleet.Tokens[0].design.Hull
	intel.Name = fmt.Sprintf("%s #%d", fleet.Tokens[0].design.Hull, fleet.Num)

	// we don't learn the fleet name, just the name of the first design in the fleet
	designIntel := d.player.GetShipDesignIntel(fleet.PlayerNum, fleet.Tokens[0].DesignNum)
	if designIntel != nil {
		intel.BaseName = designIntel.Name
		intel.Name = fmt.Sprintf("%s #%d", designIntel.Name, fleet.Num)
	}

	if discoverName {
		// ally's tell us the names of their fleets
		intel.BaseName = fleet.BaseName
		intel.Name = fleet.Name
	}
	intel.Position = fleet.Position
	intel.OrbitingPlanetNum = fleet.OrbitingPlanetNum
	intel.Heading = fleet.Heading
	intel.WarpSpeed = fleet.WarpSpeed
	intel.Spec.Mass = fleet.Spec.Mass // TODO: remove this old intel.Mass
	intel.Spec.Mass = fleet.Spec.Mass
	intel.Tokens = fleet.Tokens

}

// discover cargo for an existing fleet
func (d *discover) discoverFleetCargo(fleet *Fleet) {
	player := d.player
	existingIntel := player.GetFleetIntel(fleet.PlayerNum, fleet.Num)
	if existingIntel != nil {
		existingIntel.Cargo = fleet.Cargo
		existingIntel.Spec.CargoCapacity = fleet.Spec.CargoCapacity
	}
}

func (d *discover) discoverFleetScanner(fleet *Fleet) {
	player := d.player
	existingIntel := player.GetFleetIntel(fleet.PlayerNum, fleet.Num)
	if existingIntel != nil {
		existingIntel.Spec.ScanRange = fleet.Spec.ScanRange
		existingIntel.Spec.ScanRangePen = fleet.Spec.ScanRangePen
	}
}

// discover a salvage and add it to the player's salvage intel
func (d *discover) discoverSalvage(salvage *Salvage) {
	player := d.player
	intel := player.GetSalvageIntel(salvage.Num)
	if intel == nil {
		// discover this new wormhole
		player.SalvageIntels = append(player.SalvageIntels, newSalvageIntel(salvage.PlayerNum, salvage.Num))
		intel = player.SalvageIntels[len(player.SalvageIntels)-1]

		d.log.Debug("player discovered salvage",
			slog.Int("SalvagePlayer", salvage.PlayerNum),
			slog.Int("Salvage", salvage.Num))
	}

	intel.Name = salvage.Name
	intel.PlayerNum = salvage.PlayerNum
	intel.Position = salvage.Position
	intel.Cargo = salvage.Cargo

}

// discover a minefield and add it to the player's minefield intel
func (d *discover) discoverMinefield(minefield *Minefield) {
	player := d.player
	intel := player.GetMinefieldIntel(minefield.PlayerNum, minefield.Num)
	if intel == nil {
		// discover this new minefield
		intel = newMinefieldIntel(minefield.PlayerNum, minefield.Num)
		player.MinefieldIntels = append(player.MinefieldIntels, intel)
		intel = player.MinefieldIntels[len(player.MinefieldIntels)-1]
		d.log.Debug("player discovered minefield",
			slog.Int("MinefieldPlayer", minefield.PlayerNum),
			slog.Int("Minefield", minefield.Num))
	}

	intel.Name = minefield.Name
	intel.Position = minefield.Position
	intel.MinefieldType = minefield.MinefieldType
	intel.NumMines = minefield.NumMines
}

// discover a mineralPacket and add it to the player's mineralPacket intel
func (d *discover) discoverMineralPacket(rules *Rules, mineralPacket *MineralPacket, packetPlayer *Player, target *Planet) {
	player := d.player
	intel := player.GetMineralPacketIntel(mineralPacket.PlayerNum, mineralPacket.Num)
	// packet intel is cleared every year, so no intel means this is the first time we've seen it this year
	firstSighting := intel == nil
	if intel == nil {
		// discover this new mineralPacket
		intel = newMineralPacketIntel(mineralPacket.PlayerNum, mineralPacket.Num)
		player.MineralPacketIntels = append(player.MineralPacketIntels, intel)
		intel = player.MineralPacketIntels[len(player.MineralPacketIntels)-1]
		d.log.Debug("player discovered mineral packet",
			slog.Int("MineralPacketPlayer", mineralPacket.PlayerNum),
			slog.Int("MineralPacket", mineralPacket.Num))
	}

	// tell the player once a year, no matter how many of their allies also see it
	if firstSighting && player.Num != mineralPacket.PlayerNum {
		if target.PlayerNum == player.Num {
			damage := mineralPacket.estimateDamage(rules, packetPlayer, target, player)
			messager.mineralPacketDiscoveredTargettingPlayer(player, mineralPacket, target, damage)
		} else {
			messager.mineralPacketDiscovered(player, mineralPacket, target)
		}
	}

	intel.Name = mineralPacket.Name
	intel.Position = mineralPacket.Position
	intel.Heading = mineralPacket.Heading
	intel.WarpSpeed = mineralPacket.WarpSpeed
	intel.Cargo = mineralPacket.Cargo
	intel.TargetPlanetNum = mineralPacket.TargetPlanetNum
}

func (d *discover) discoverMineralPacketScanner(mineralPacket *MineralPacket) {
	player := d.player
	existingIntel := player.GetMineralPacketIntel(mineralPacket.PlayerNum, mineralPacket.Num)
	if existingIntel != nil {
		existingIntel.ScanRange = mineralPacket.ScanRange
		existingIntel.ScanRangePen = mineralPacket.ScanRangePen
	}
}

func (d *discover) discoverMineralPacketCargo(mineralPacket *MineralPacket) {
	player := d.player
	existingIntel := player.GetMineralPacketIntel(mineralPacket.PlayerNum, mineralPacket.Num)
	if existingIntel != nil {
		existingIntel.Cargo = mineralPacket.Cargo
	}
}

// discover a player's design. This is a noop if we already know about
// the design and aren't discovering slots
func (d *discover) discoverDesign(design *ShipDesign, discoverSlots bool) {
	player := d.player
	intel := player.GetShipDesignIntel(design.PlayerNum, design.Num)
	if intel == nil {
		// create a new intel for this design
		intel = &ShipDesign{
			Name:          design.Hull,
			PlayerNum:     design.PlayerNum,
			Num:           design.Num,
			Hull:          design.Hull,
			HullSetNumber: design.HullSetNumber,
		}

		// discover mass even without scanning components
		intel.Spec.Mass = design.Spec.Mass

		// save this new design to our intel
		player.ShipDesignIntels = append(player.ShipDesignIntels, intel)
		intel = player.ShipDesignIntels[len(player.ShipDesignIntels)-1]

		d.log.Debug("player discovered design",
			slog.Int("ShipDesignPlayer", design.PlayerNum),
			slog.Int("ShipDesign", design.Num))
	}

	if intel.Hull != design.Hull ||
		intel.HullSetNumber != design.HullSetNumber ||
		intel.Spec.Mass != design.Spec.Mass ||
		(len(intel.Slots) != 0 && !design.SlotsEqual(intel.Slots)) {

		// we discovered a design with this number already, but this is a new design
		// rediscover it
		intel.Name = design.Hull
		intel.PlayerNum = design.PlayerNum
		intel.Num = design.Num
		intel.Hull = design.Hull
		intel.HullSetNumber = design.HullSetNumber
		intel.Spec = ShipDesignSpec{
			Mass: design.Spec.Mass,
		}
		intel.Slots = []ShipDesignSlot{}
		d.log.Debug("player rediscovered design",
			slog.Int("ShipDesignPlayer", design.PlayerNum),
			slog.Int("ShipDesign", design.Num))

	}

	// the hull tells us the class of ship
	intel.Spec.ShipClass = design.Spec.ShipClass

	// discover slots if we haven't already and this scanner discovers them
	if discoverSlots {
		if len(intel.Slots) == 0 {
			// our first time discovering slots
			intel.Slots = make([]ShipDesignSlot, len(design.Slots))
			copy(intel.Slots, design.Slots)
		}

		// if we discovered slots, also discover the name
		intel.Name = design.Name

		// discover stats about the design
		intel.Spec.Mass = design.Spec.Mass
		intel.Spec.Armor = design.Spec.Armor
		intel.Spec.Shields = design.Spec.Shields
		intel.Spec.PowerRating = design.Spec.PowerRating
		intel.Spec.FuelCapacity = design.Spec.FuelCapacity
		intel.Spec.Movement = design.Spec.Movement
		intel.Spec.Initiative = design.Spec.Initiative
		intel.Spec.CloakPercent = design.Spec.CloakPercent
		intel.Spec.BeamBonus = design.Spec.BeamBonus
		intel.Spec.BeamDefense = design.Spec.BeamDefense
		intel.Spec.TorpedoBonus = design.Spec.TorpedoBonus
		intel.Spec.TorpedoJamming = design.Spec.TorpedoJamming
		intel.Spec.ReduceCloaking = design.Spec.ReduceCloaking
		intel.Spec.ReduceMovement = design.Spec.ReduceMovement

		d.log.Debug("player discovered design slots",
			slog.Int("ShipDesignPlayer", design.PlayerNum),
			slog.Int("ShipDesign", design.Num))
	}
}

// discover a wormhole and add it to the player's wormhole intel
func (d *discover) discoverWormhole(wormhole *Wormhole) {
	player := d.player
	intel := player.GetWormholeIntel(wormhole.Num)
	if intel == nil {
		// discover this new wormhole
		player.WormholeIntels = append(player.WormholeIntels, newWormholeIntel(wormhole.Num))
		intel = player.WormholeIntels[len(player.WormholeIntels)-1]
		d.log.Debug("player discovered wormhole",
			slog.Int("Wormhole", wormhole.Num))
	}

	intel.Name = wormhole.Name
	intel.Position = wormhole.Position
	intel.Stability = wormhole.Stability
}

func (d *discover) discoverWormholeLink(wormhole1, wormhole2 *Wormhole) {
	player := d.player
	intel1 := player.GetWormholeIntel(wormhole1.Num)
	if intel1 == nil {
		// discover this new wormhole
		player.WormholeIntels = append(player.WormholeIntels, newWormholeIntel(wormhole1.Num))
		intel1 = player.WormholeIntels[len(player.WormholeIntels)-1]
		d.log.Debug("player discovered wormhole1 link", slog.Int("Wormhole1", wormhole1.Num))
	}

	intel2 := player.GetWormholeIntel(wormhole2.Num)
	if intel2 == nil {
		// discover this new wormhole
		player.WormholeIntels = append(player.WormholeIntels, newWormholeIntel(wormhole2.Num))
		intel2 = player.WormholeIntels[len(player.WormholeIntels)-1]
		d.log.Debug("player discovered wormhole2 link", slog.Int("Wormhole2", wormhole1.Num))
	}

	intel1.Name = wormhole1.Name
	intel1.Position = wormhole1.Position
	intel1.Stability = wormhole1.Stability
	intel1.DestinationNum = wormhole1.DestinationNum

	intel2.Name = wormhole2.Name
	intel2.Position = wormhole2.Position
	intel2.Stability = wormhole2.Stability
	intel2.DestinationNum = wormhole2.DestinationNum
}

// forget about a wormhole
func (d *discover) forgetWormhole(num int) {
	player := d.player
	intel := player.GetWormholeIntel(num)

	if intel == nil {
		// no wormhole to forget
		return
	}

	// remeber the dest
	dest := intel.DestinationNum

	// forget this wormhole
	player.WormholeIntels = slices.DeleteFunc(player.WormholeIntels, func(w *Wormhole) bool { return w.Num == num })
	d.log.Debug("player forgot wormhole", slog.Int("Wormhole", num))

	// if we knew the destination, remove the link
	intelLink := player.GetWormholeIntel(dest)
	if intelLink != nil {
		intelLink.DestinationNum = None
	}
}

// discover a mysteryTrader and add it to the player's mysteryTrader intel
func (d *discover) discoverMysteryTrader(mysteryTrader *MysteryTrader) {
	player := d.player
	intel := player.GetMysteryTraderIntel(mysteryTrader.Num)
	if intel == nil {
		// discover this new mysteryTrader
		player.MysteryTraderIntels = append(player.MysteryTraderIntels, newMysteryTraderIntel(mysteryTrader.Num))
		intel = player.MysteryTraderIntels[len(player.MysteryTraderIntels)-1]
		d.log.Debug("player discovered mysteryTrader", slog.Int("MysteryTrader", mysteryTrader.Num))
	}

	intel.Name = mysteryTrader.Name
	intel.Position = mysteryTrader.Position
	intel.Heading = mysteryTrader.Heading
	intel.WarpSpeed = mysteryTrader.WarpSpeed
	intel.RequestedBoon = mysteryTrader.RequestedBoon
	// make sure the player knows if they were rewarded by this trader
	intel.Spec.Rewarded = mysteryTrader.rewardedPlayer(player.Num)
}

// discover a player's race
func (d *discover) discoverPlayer(player *Player) {
	intel := &d.player.Intels.PlayerIntels[player.Num-1]

	if !intel.Seen {
		d.log.Debug("player discovered", slog.String("player", d.player.Name), slog.String("discovered", player.Name))
		messager.playerDiscovered(d.player, player)
		intel.Seen = true
		intel.Name = player.Name
		intel.Color = player.Color
		intel.RaceName = player.Race.Name
		intel.RacePluralName = player.Race.PluralName
	}
}

// discover a player's score history. The first hiddenYears of history are left empty
// so players can't see how other players started the game.
func (d *discover) discoverPlayerScores(player *Player, hiddenYears int) {
	intel := &d.player.Intels.ScoreIntels[player.Num-1]

	intel.ScoreHistory = make([]PlayerScore, len(player.ScoreHistory))
	if hiddenYears < len(player.ScoreHistory) {
		copy(intel.ScoreHistory[hiddenYears:], player.ScoreHistory[hiddenYears:])
	}
}

func (d *discovererWithAllies) discoverPlayer(player *Player) {
	d.playerDiscoverer.discoverPlayer(player)
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != player.Num {
			allyDiscoverer.discoverPlayer(player)
		}
	}
}
func (d *discovererWithAllies) discoverPlayerScores(player *Player, hiddenYears int) {
	d.playerDiscoverer.discoverPlayerScores(player, hiddenYears)
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != player.Num {
			allyDiscoverer.discoverPlayerScores(player, hiddenYears)
		}
	}
}
func (d *discovererWithAllies) discoverPlanet(rules *Rules, planet *Planet, penScanned, mapSharing bool) error {
	if err := d.playerDiscoverer.discoverPlanet(rules, planet, penScanned, mapSharing); err != nil {
		return err
	}
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != planet.PlayerNum {
			if err := allyDiscoverer.discoverPlanet(rules, planet, penScanned, mapSharing); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *discovererWithAllies) discoverPlanetWithoutStarbase(rules *Rules, planet *Planet) error {
	if err := d.playerDiscoverer.discoverPlanetWithoutStarbase(rules, planet); err != nil {
		return err
	}
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != planet.PlayerNum {
			if err := allyDiscoverer.discoverPlanetWithoutStarbase(rules, planet); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *discovererWithAllies) clearPlanetOwnerIntel(planet *Planet) error {
	if err := d.playerDiscoverer.clearPlanetOwnerIntel(planet); err != nil {
		return err
	}
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != planet.PlayerNum {
			if err := allyDiscoverer.clearPlanetOwnerIntel(planet); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *discovererWithAllies) discoverPlanetStarbase(planet *Planet) error {
	if err := d.playerDiscoverer.discoverPlanetStarbase(planet); err != nil {
		return err
	}
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != planet.PlayerNum {
			if err := allyDiscoverer.discoverPlanetStarbase(planet); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *discovererWithAllies) discoverPlanetCargo(planet *Planet) error {
	if err := d.playerDiscoverer.discoverPlanetCargo(planet); err != nil {
		return err
	}
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != planet.PlayerNum {
			if err := allyDiscoverer.discoverPlanetCargo(planet); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *discovererWithAllies) discoverPlanetScanner(planet *Planet) error {
	if err := d.playerDiscoverer.discoverPlanetScanner(planet); err != nil {
		return err
	}
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != planet.PlayerNum {
			if err := allyDiscoverer.discoverPlanetScanner(planet); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *discovererWithAllies) discoverPlanetTerraformability(planetNum int) error {
	if err := d.playerDiscoverer.discoverPlanetTerraformability(planetNum); err != nil {
		return err
	}
	for _, allyDiscoverer := range d.allyDiscoverers {
		if err := allyDiscoverer.discoverPlanetTerraformability(planetNum); err != nil {
			return err
		}
	}
	return nil
}

func (d *discovererWithAllies) discoverFleet(fleet *Fleet, discoverName bool) {
	d.playerDiscoverer.discoverFleet(fleet, discoverName)
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != fleet.PlayerNum {
			allyDiscoverer.discoverFleet(fleet, discoverName)
		}
	}
}

func (d *discovererWithAllies) discoverFleetCargo(fleet *Fleet) {
	d.playerDiscoverer.discoverFleetCargo(fleet)
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != fleet.PlayerNum {
			allyDiscoverer.discoverFleetCargo(fleet)
		}
	}
}

func (d *discovererWithAllies) discoverFleetScanner(fleet *Fleet) {
	d.playerDiscoverer.discoverFleetScanner(fleet)
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != fleet.PlayerNum {
			allyDiscoverer.discoverFleetScanner(fleet)
		}
	}
}

func (d *discovererWithAllies) discoverMinefield(minefield *Minefield) {
	d.playerDiscoverer.discoverMinefield(minefield)
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != minefield.PlayerNum {
			allyDiscoverer.discoverMinefield(minefield)
		}
	}
}

func (d *discovererWithAllies) discoverMineralPacket(rules *Rules, mineralPacket *MineralPacket, packetPlayer *Player, target *Planet) {
	d.playerDiscoverer.discoverMineralPacket(rules, mineralPacket, packetPlayer, target)
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != mineralPacket.PlayerNum {
			allyDiscoverer.discoverMineralPacket(rules, mineralPacket, packetPlayer, target)
		}
	}
}

func (d *discovererWithAllies) discoverMineralPacketScanner(mineralPacket *MineralPacket) {
	d.playerDiscoverer.discoverMineralPacketScanner(mineralPacket)
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != mineralPacket.PlayerNum {
			allyDiscoverer.discoverMineralPacketScanner(mineralPacket)
		}
	}
}

func (d *discovererWithAllies) discoverMineralPacketCargo(mineralPacket *MineralPacket) {
	d.playerDiscoverer.discoverMineralPacketCargo(mineralPacket)
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != mineralPacket.PlayerNum {
			allyDiscoverer.discoverMineralPacketCargo(mineralPacket)
		}
	}
}

func (d *discovererWithAllies) discoverSalvage(salvage *Salvage) {
	d.playerDiscoverer.discoverSalvage(salvage)
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != salvage.PlayerNum {
			allyDiscoverer.discoverSalvage(salvage)
		}
	}
}

func (d *discovererWithAllies) discoverWormhole(wormhole *Wormhole) {
	d.playerDiscoverer.discoverWormhole(wormhole)
	for _, allyDiscoverer := range d.allyDiscoverers {
		allyDiscoverer.discoverWormhole(wormhole)
	}
}

func (d *discovererWithAllies) discoverWormholeLink(wormhole1, wormhole2 *Wormhole) {
	d.playerDiscoverer.discoverWormholeLink(wormhole1, wormhole2)
	for _, allyDiscoverer := range d.allyDiscoverers {
		allyDiscoverer.discoverWormholeLink(wormhole1, wormhole2)
	}
}

func (d *discovererWithAllies) forgetWormhole(num int) {
	d.playerDiscoverer.forgetWormhole(num)
	for _, allyDiscoverer := range d.allyDiscoverers {
		allyDiscoverer.forgetWormhole(num)
	}
}

func (d *discovererWithAllies) discoverMysteryTrader(mysteryTrader *MysteryTrader) {
	d.playerDiscoverer.discoverMysteryTrader(mysteryTrader)
	for _, allyDiscoverer := range d.allyDiscoverers {
		allyDiscoverer.discoverMysteryTrader(mysteryTrader)
	}
}

func (d *discovererWithAllies) discoverDesign(design *ShipDesign, discoverSlots bool) {
	d.playerDiscoverer.discoverDesign(design, discoverSlots)
	for _, allyDiscoverer := range d.allyDiscoverers {
		if allyDiscoverer.player.Num != design.PlayerNum {
			allyDiscoverer.discoverDesign(design, discoverSlots)
		}
	}
}
